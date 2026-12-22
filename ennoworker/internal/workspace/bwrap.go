package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func (m *Manager) Command(shell, command string) (*exec.Cmd, error) {
	if shell == "" {
		shell = "/bin/sh"
	}
	if m.Mode == SandboxNone {
		cmd := exec.Command(shell, "-lc", command)
		cmd.Dir = m.Jail.Root()
		return cmd, nil
	}
	return m.bwrapCommand(shell, command, true)
}

func (m *Manager) CommandArgs(executable string, commandArgs ...string) (*exec.Cmd, error) {
	return m.commandArgs(context.Background(), executable, false, commandArgs...)
}

// CommandArgsReadOnly executes argv with a read-only workspace mount when the
// sandbox is enabled. SandboxNone still relies on the caller's command-level
// validation, but retains direct argv execution with no shell interpolation.
func (m *Manager) CommandArgsReadOnly(executable string, commandArgs ...string) (*exec.Cmd, error) {
	return m.commandArgs(context.Background(), executable, true, commandArgs...)
}

func (m *Manager) CommandArgsReadOnlyContext(ctx context.Context, executable string, commandArgs ...string) (*exec.Cmd, error) {
	return m.commandArgs(ctx, executable, true, commandArgs...)
}

func (m *Manager) commandArgs(ctx context.Context, executable string, readOnly bool, commandArgs ...string) (*exec.Cmd, error) {
	if executable == "" {
		return nil, fmt.Errorf("executable is required")
	}
	if m.Mode == SandboxNone {
		cmd := exec.CommandContext(ctx, executable, commandArgs...)
		cmd.Dir = m.Jail.Root()
		return cmd, nil
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, fmt.Errorf("bubblewrap is required for sandbox mode bwrap: %w", err)
	}
	args := buildBwrapArgsMode(m, readOnly)
	args = append(args, executable)
	args = append(args, commandArgs...)
	return exec.CommandContext(ctx, bwrap, args...), nil
}

func (m *Manager) bwrapCommand(shell, command string, withShell bool) (*exec.Cmd, error) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, fmt.Errorf("bubblewrap is required for sandbox mode bwrap: %w", err)
	}
	args := buildBwrapArgs(m)
	if withShell {
		args = append(args, shell, "-lc", command)
	} else {
		args = append(args, shell)
	}
	return exec.Command(bwrap, args...), nil
}

// buildBwrapArgs builds the shared bwrap argument list for both Command and CommandArgs.
func buildBwrapArgs(m *Manager) []string {
	return buildBwrapArgsMode(m, false)
}

func buildBwrapArgsMode(m *Manager, readOnlyWorkspace bool) []string {
	args := []string{
		"--die-with-parent", "--new-session", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
		"--unshare-net", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
	}
	for _, path := range []string{"/usr", "/bin", "/lib", "/lib64"} {
		if _, err := os.Stat(path); err == nil {
			args = append(args, "--ro-bind", path, path)
		}
	}

	// Bind workspace. Inspection-only tools use a separate read-only command
	// path even when the same Manager also serves mutation-capable tools.
	workspaceBind := "--bind"
	if readOnlyWorkspace {
		workspaceBind = "--ro-bind"
	}
	args = append(args, workspaceBind, m.Jail.Root(), "/workspace")
	// Mask the workspace config dir: hooks and tool policy patches are loaded
	// from the host side, and the agent must not be able to rewrite them from
	// inside the sandbox (a shell redirect bypasses the write-tool jail check).
	args = append(args, "--tmpfs", "/workspace/.ennote")

	// The default workspace binds the repository writable, so .git/config is
	// agent-writable. Host-side worktree operations run with the Worker's own
	// privileges, and hostGitOverrides cannot enumerate attribute-driven filter,
	// merge and textconv drivers by name — so the planting surface is closed here
	// rather than at the git invocation. The worktree path below already narrows
	// the shared git dir, and a read-only workspace bind is read-only throughout.
	if m.Worktree == nil && !readOnlyWorkspace {
		gitDir := filepath.Join(m.Jail.Root(), ".git")
		if info, err := os.Lstat(gitDir); err == nil && info.IsDir() {
			// Self-bind: .git becomes a mount point so it cannot be renamed or
			// unlinked out from under the read-only overlays below. Its contents
			// stay writable because git creates index.lock, COMMIT_EDITMSG and
			// friends directly in it, so a read-only .git would break every commit.
			args = append(args, "--bind", gitDir, "/workspace/.git")
			// info is bound as a DIRECTORY, not info/attributes as a file: git init
			// always creates info/ (with exclude), and a read-only directory both
			// refuses an attributes write and refuses creating the file at all.
			// Masking the absent file with /dev/null instead made every git command
			// warn about an inaccessible attributes path — the same lesson the
			// alternates mask taught. info/exclude is host-owned, so read-only costs
			// the agent nothing it legitimately writes.
			for _, name := range []string{"config", "hooks", "info"} {
				source := filepath.Join(gitDir, name)
				if _, err := os.Lstat(source); err != nil {
					// --ro-bind needs an existing source, and an absent path left
					// unbound could be created from inside the sandbox. /dev/null
					// still occupies the mount point and reads as no such file.
					source = "/dev/null"
				}
				args = append(args, "--ro-bind", source, "/workspace/.git/"+name)
			}
		}
	}

	// Linked-worktree isolation: the worktree's .git file points at the shared
	// git directory outside /workspace, so git needs it bound at its real host
	// path. Bind it read-only and overlay writable only on the subpaths a
	// commit must write: the object store, this task's ref prefix directory
	// (ref locks need the parent dir writable), this task's reflog directory,
	// and this task's admin dir. Canonical config/hooks/packed-refs, other
	// branches and other branches' reflogs stay read-only.
	if m.Worktree != nil {
		g := m.Worktree.CommonDir
		args = append(args, "--ro-bind", g, g)
		args = append(args, "--ro-bind", filepath.Join(g, "refs"), filepath.Join(g, "refs"))
		// Read-only commands (git status/diff/log run with --no-optional-locks)
		// get no writable overlays: the read-only guarantee holds at the
		// sandbox boundary, not only via the tool-layer subcommand whitelist.
		if !readOnlyWorkspace {
			// bwrap --bind requires an existing source: a repository with
			// core.logAllRefUpdates=false (or a pruned .git) has no logs dir,
			// and binding it unconditionally would fail every sandboxed
			// command with an opaque bwrap error. Skip absent subdirs; git
			// works without reflogs, and a missing object store surfaces as a
			// git error instead.
			objects := filepath.Join(g, "objects")
			if _, err := os.Stat(objects); err == nil {
				args = append(args, "--bind", objects, objects)
				// The object store must stay writable (a commit creates loose
				// objects there), but its control files must not be: points
				// written into objects/info/alternates redirect object lookups
				// for the whole canonical repository and persist on the host
				// after the sandbox exits. Mask both alternates files read-only
				// — an existing file is bound to itself so reads still resolve,
				// an absent one is bound to /dev/null so git cannot create it
				// from inside the sandbox.
				infoDir := filepath.Join(objects, "info")
				if info, err := os.Stat(infoDir); err == nil && info.IsDir() {
					for _, name := range []string{"alternates", "http-alternates"} {
						masked := filepath.Join(infoDir, name)
						source := ""
						switch {
						case fileExists(masked):
							// A repository that legitimately uses alternates keeps
							// its reads; only the write is removed.
							source = masked
						case name == "alternates" && isEmptyFile(m.Worktree.AlternatesMask):
							// An empty file reads as "no alternates" and keeps git
							// quiet, unlike a masked character device.
							source = m.Worktree.AlternatesMask
						default:
							source = "/dev/null"
						}
						args = append(args, "--ro-bind", source, masked)
					}
				}
			}
			// Reflogs: a ref update is refused when its reflog cannot be
			// appended, so the task branch's reflog directory must be
			// writable. Everything else under logs/ (other branches' audit
			// trail) inherits the read-only common bind.
			if dir := writableRefLogDir(g, m.Worktree.RefLogPrefixDir); dir != "" {
				args = append(args, "--bind", dir, dir)
			}
			if m.Worktree.RefPrefixDir != "" {
				args = append(args, "--bind", m.Worktree.RefPrefixDir, m.Worktree.RefPrefixDir)
			}
			if m.Worktree.AdminDir != "" {
				args = append(args, "--bind", m.Worktree.AdminDir, m.Worktree.AdminDir)
			}
			// The alternates mask source lives in the admin dir, which is
			// writable: without this it could be poisoned by one command and
			// bound as alternates for the next. Pin it read-only AFTER the admin
			// bind so the overlay order wins.
			if m.Worktree.AlternatesMask != "" {
				if _, err := os.Stat(m.Worktree.AlternatesMask); err == nil {
					args = append(args, "--ro-bind", m.Worktree.AlternatesMask, m.Worktree.AlternatesMask)
				}
			}
		}
	}

	// Bind skills read-only
	if m.SkillsDir != "" {
		skills, err := filepath.Abs(m.SkillsDir)
		if err == nil {
			args = append(args, "--ro-bind", skills, "/skills")
		}
	}

	// Bind runtime I/O
	if m.RuntimeHostDir != "" {
		runtimeDir, err := filepath.Abs(m.RuntimeHostDir)
		if err == nil {
			args = append(args, "--bind", runtimeDir, "/runtime")
		}
	}

	args = append(args, "--chdir", "/workspace")
	return args
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// isEmptyFile is the alternates-mask precondition: a non-empty file would be
// read as alternates paths, so a mask with content is not usable as one.
func isEmptyFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() == 0
}

// writableRefLogDir returns the narrowest existing directory that must be
// writable for the task branch's reflog, or "" when the repository keeps no
// reflogs at all (git then refuses nothing). The exact prefix directory exists
// once the branch does; walking up to logs/refs/heads covers a repository whose
// reflog was created without the branch's own directory (git creates missing
// fan-out directories lazily, and the ref surface already confines which branch
// may be written, so a wider reflog parent grants no extra ref reach).
func writableRefLogDir(commonDir, refLogPrefixDir string) string {
	if refLogPrefixDir == "" {
		return ""
	}
	limit := filepath.Join(commonDir, "logs", "refs", "heads")
	dir := filepath.Clean(refLogPrefixDir)
	// Only a path INSIDE logs/refs/heads may be widened: anything else would put
	// a writable bind outside the reflog tree.
	if !strings.HasPrefix(dir, limit+string(os.PathSeparator)) {
		return ""
	}
	for {
		// Lstat: a symlinked reflog directory must not become a writable bind
		// somewhere else. A non-directory (symlink, file) walks up instead.
		if info, err := os.Lstat(dir); err == nil && info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		// logs/refs/heads itself is the widest acceptable fallback: it grants no
		// ref reach beyond the ref surface the same sandbox already allows.
		if parent == dir || (parent != limit && !strings.HasPrefix(parent, limit+string(os.PathSeparator))) {
			return ""
		}
		dir = parent
	}
}
