package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type SandboxMode string

const (
	SandboxBubblewrap SandboxMode = "bwrap"
	SandboxNone       SandboxMode = "none"
)

// Manager controls workspace isolation and skill snapshot access.
type Manager struct {
	Jail              *Jail
	RuntimeHostDir    string // host path for output capture
	RuntimeVisibleDir string // sandbox-visible path for env vars
	SkillsDir         string // host path for skills snapshot
	Mode              SandboxMode
	// ProtectedPaths are host paths that degraded (SandboxNone) commands may
	// not reference. They cover the Ennote home, whose config holds provider
	// credentials that plain host execution could otherwise read.
	ProtectedPaths []string
	// Worktree, when set, narrows the shared git directory bind for a linked
	// worktree workspace (Jail.Root() is the worktree root). The common git
	// directory is bound read-only; only the object store, this task's ref
	// prefix directory, reflogs and this task's worktree admin are writable.
	// nil keeps today's single canonical-workspace bind.
	Worktree *WorktreeMount
}

// WorktreeMount carries the narrowed git-directory binds for an isolated
// linked-worktree workspace. All paths are canonical absolute host paths.
// CommonDir is the shared git directory (bound read-only); RefPrefixDir is
// refs/heads/<namespace> and AdminDir is worktrees/<name>, the only writable
// git subpaths besides the object store and reflogs derived from CommonDir.
type WorktreeMount struct {
	CommonDir    string
	RefPrefixDir string
	// RefLogPrefixDir is the reflog directory for the task branch's parent
	// (common/logs/refs/heads/<parent>). A ref update must append its reflog or
	// git refuses the update outright, so this is the narrowest writable reflog
	// surface that keeps commits working: other branches' reflogs keep the
	// read-only common bind.
	RefLogPrefixDir string
	// AlternatesMask is a zero-byte file the sandbox binds over
	// objects/info/alternates when the repository has none: an empty file reads
	// as "no alternates" while no file means git cannot create one from inside
	// the sandbox. It lives in the worktree's own admin dir, so the child cannot
	// widen anything by touching it.
	AlternatesMask string
	AdminDir       string
}

// NewManager creates a Manager with workspace-only (backward compatible).
func NewManager(root, runtimeDir, skillsDir string, mode SandboxMode) (*Manager, error) {
	jail, err := NewJail(root)
	if err != nil {
		return nil, err
	}
	return newManagerWithJail(jail, runtimeDir, runtimeDir, skillsDir, mode)
}

// NewManagerWithSkills creates a dual-mount Manager.
func NewManagerWithSkills(workspaceRoot, runtimeHostDir, skillsRoot string, mode SandboxMode) (*Manager, error) {
	jail, err := NewJailWithSkills(workspaceRoot, skillsRoot)
	if err != nil {
		return nil, err
	}
	runtimeVisible := runtimeHostDir
	if mode == SandboxBubblewrap {
		runtimeVisible = "/runtime"
	}
	return newManagerWithJail(jail, runtimeHostDir, runtimeVisible, skillsRoot, mode)
}

func newManagerWithJail(jail *Jail, runtimeHostDir, runtimeVisibleDir, skillsDir string, mode SandboxMode) (*Manager, error) {
	if mode != SandboxBubblewrap && mode != SandboxNone {
		return nil, fmt.Errorf("unsupported sandbox mode: %s", mode)
	}

	// Create host runtime dir
	if runtimeHostDir != "" {
		abs, err := filepath.Abs(runtimeHostDir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return nil, err
		}
		runtimeHostDir = abs
	}

	// Verify runtime I/O doesn't overlap with mounts. This is a security
	// boundary, not just a usability check: the runtime dir lives under
	// ENNOTE_HOME (bootstrap token, provider credentials, hook config), so an
	// overlapping workspace root would bind those into the sandbox. Relaxing
	// or skipping it reopens the workspace-config trust chain. An empty
	// runtimeDir is rejected rather than skipping the check — no production
	// caller has a legitimate empty case, and skipping would silently disable
	// the boundary.
	if runtimeHostDir == "" {
		return nil, fmt.Errorf("runtime I/O dir is required")
	}
	if err := jail.VerifyNoOverlap(runtimeHostDir); err != nil {
		return nil, fmt.Errorf("runtime I/O overlap: %w", err)
	}

	if skillsDir != "" {
		abs, err := filepath.Abs(skillsDir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return nil, err
		}
		skillsDir = abs
	}

	m := &Manager{
		Jail:              jail,
		RuntimeHostDir:    runtimeHostDir,
		RuntimeVisibleDir: runtimeVisibleDir,
		SkillsDir:         skillsDir,
		Mode:              mode,
	}
	// The workspace .ennote dir holds trust-gated config the agent must not
	// rewrite. bwrap masks it; in degraded mode the command guard rejects it
	// (its hidden-dir basename matches as a path component).
	m.ProtectedPaths = append(m.ProtectedPaths, filepath.Join(jail.Root(), ".ennote"))

	// Verify runtime I/O
	if err := m.verifyRuntimeIO(); err != nil {
		return nil, err
	}

	return m, nil
}

func (m *Manager) verifyRuntimeIO() error {
	abs, err := filepath.Abs(m.RuntimeHostDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return err
	}
	return nil
}

func (m *Manager) Degraded() bool { return m.Mode == SandboxNone }

// ProtectHome registers the Ennote home directory as unreadable for degraded
// command execution. Only SandboxNone is affected; bwrap already hides it.
func (m *Manager) ProtectHome(home string) {
	if home == "" {
		return
	}
	abs, err := filepath.Abs(home)
	if err != nil {
		return
	}
	m.ProtectedPaths = append(m.ProtectedPaths, filepath.Clean(abs))
}

// ValidateCommand fails closed for degraded shell commands. Words are
// reconstructed from their literal parts, so a path assembled by quotes,
// backslash escapes, brace expansion or an unquoted glob is rejected just like
// a plain literal. Every expansion or substitution is rejected too, because it
// can become that path after the shell starts. This is not a sandbox. bwrap is
// the isolation boundary.
func (m *Manager) ValidateCommand(command string) error {
	if m.Mode != SandboxNone {
		return nil
	}
	return m.rejectShellCommand(command)
}

// ValidateArgv checks structured arguments without shell parsing. exec does
// not expand $VAR, ~, globs or braces, so only a literal protected path (and a
// protected home directory name used as a path component) is rejected.
func (m *Manager) ValidateArgv(argv []string) error {
	if m.Mode != SandboxNone {
		return nil
	}
	for _, arg := range argv {
		if m.literalHitsHome(arg) {
			return m.protectedPathError()
		}
	}
	return nil
}

func (m *Manager) Probe(ctx context.Context) error {
	if m.Mode == SandboxNone {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd, err := m.Command("/bin/sh", "test \"$(pwd)\" = /workspace")
	if err != nil {
		return err
	}
	output := make(chan struct {
		data []byte
		err  error
	}, 1)
	go func() {
		data, err := cmd.CombinedOutput()
		output <- struct {
			data []byte
			err  error
		}{data: data, err: err}
	}()
	select {
	case result := <-output:
		if result.err != nil {
			return fmt.Errorf("bubblewrap probe failed: %w: %s", result.err, string(result.data))
		}
		return nil
	case <-probeCtx.Done():
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return fmt.Errorf("bubblewrap probe timed out: %w", probeCtx.Err())
	}
}
