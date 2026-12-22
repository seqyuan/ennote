package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBubblewrapArgsIsolateNetworkAndDeviceTree(t *testing.T) {
	jail, err := NewJail(t.TempDir())
	require.NoError(t, err)
	manager := &Manager{Jail: jail, Mode: SandboxBubblewrap}

	args := buildBwrapArgs(manager)
	assert.Contains(t, args, "--unshare-net")
	assert.Contains(t, args, "--unshare-pid")
	dev := -1
	for index, value := range args {
		if value == "--dev" {
			dev = index
		}
	}
	require.NotEqual(t, -1, dev)
	require.Less(t, dev+1, len(args))
	assert.Equal(t, "/dev", args[dev+1])
	assert.Contains(t, args, "--ro-bind")
	assert.NotContains(t, args, "/host")
}

func TestSandboxNoneRejectsProtectedHomePaths(t *testing.T) {
	manager, err := NewManager(t.TempDir(), t.TempDir(), "", SandboxNone)
	require.NoError(t, err)
	home := t.TempDir()
	manager.ProtectHome(home)

	require.ErrorContains(t, manager.ValidateCommand("cat "+home+"/config/provider-auth.json"), "cannot access the Ennote home")
	require.ErrorContains(t, manager.ValidateCommand("cat ~/.ennote/config/provider-auth.json"), "cannot access the Ennote home")
	require.ErrorContains(t, manager.ValidateCommand(`cat "$HOME/.ennote/config/provider-auth.json"`), "cannot access the Ennote home")
	require.ErrorContains(t, manager.ValidateCommand("echo $PATH"), "cannot access the Ennote home")
	require.NoError(t, manager.ValidateCommand("echo hello"))
	require.NoError(t, manager.ValidateArgv([]string{"echo", "$PATH"}))
	require.ErrorContains(t, manager.ValidateArgv([]string{"cat", home + "/config/provider-auth.json"}), "cannot access the Ennote home")

	manager.Mode = SandboxBubblewrap
	require.NoError(t, manager.ValidateCommand("cat "+home+"/config/provider-auth.json"))
	require.NoError(t, manager.ValidateCommand("echo $PATH"))
}

func TestBubblewrapMasksWorkspaceConfigDir(t *testing.T) {
	manager, err := NewManager(t.TempDir(), t.TempDir(), "", SandboxBubblewrap)
	require.NoError(t, err)
	args := buildBwrapArgs(manager)
	found := false
	for i, value := range args {
		if value == "--tmpfs" && i+1 < len(args) && args[i+1] == "/workspace/.ennote" {
			found = true
		}
	}
	assert.True(t, found, "bwrap must mask /workspace/.ennote so shell redirects cannot rewrite trust-gated config")
}

func TestSandboxNoneRejectsWorkspaceConfigDir(t *testing.T) {
	root := t.TempDir()
	manager, err := NewManager(root, t.TempDir(), "", SandboxNone)
	require.NoError(t, err)
	require.Error(t, manager.ValidateCommand("echo '{}' > .ennote/config.json"))
	require.Error(t, manager.ValidateCommand("cat "+root+"/.ennote/config.json"))
	require.NoError(t, manager.ValidateCommand("echo hello > notes.txt"))
}

// bindMode returns the bwrap bind flag ("--bind"/"--ro-bind") for dest, or ""
// when the path is not bound. The last bind for a dest wins (overlay order).
func bindMode(args []string, dest string) string {
	mode := ""
	for i := 0; i+2 < len(args); i++ {
		if (args[i] == "--bind" || args[i] == "--ro-bind") && args[i+2] == dest {
			mode = args[i]
		}
	}
	return mode
}

func TestBubblewrapNarrowsWorktreeGitDirBinds(t *testing.T) {
	wtRoot := t.TempDir()
	jail, err := NewJail(wtRoot)
	require.NoError(t, err)
	g := filepath.Join(t.TempDir(), ".git")
	flowRun := filepath.Join("ennote", "flow", "task")
	refPrefix := filepath.Join(g, "refs", "heads", flowRun)
	reflogPrefix := filepath.Join(g, "logs", "refs", "heads", flowRun)
	admin := filepath.Join(g, "worktrees", "flow-task")
	for _, dir := range []string{
		filepath.Join(g, "objects", "info"), filepath.Join(g, "logs", "refs", "heads"),
		refPrefix, reflogPrefix, admin,
	} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	manager := &Manager{
		Jail: jail,
		Mode: SandboxBubblewrap,
		Worktree: &WorktreeMount{
			CommonDir:       g,
			RefPrefixDir:    refPrefix,
			RefLogPrefixDir: reflogPrefix,
			AdminDir:        admin,
		},
	}

	args := buildBwrapArgs(manager)
	assert.Equal(t, "--bind", bindMode(args, "/workspace"), "worktree root is the writable workspace")
	assert.Equal(t, "--ro-bind", bindMode(args, g), "shared git dir is read-only")
	assert.Equal(t, "--bind", bindMode(args, filepath.Join(g, "objects")), "object store writable")
	assert.Equal(t, "--ro-bind", bindMode(args, filepath.Join(g, "refs")), "refs read-only overall")
	assert.Equal(t, "--bind", bindMode(args, refPrefix), "own ref prefix dir writable")
	// Reflogs are narrowed to this task's branch: a ref update must append its
	// reflog, but other branches' audit trail is not this run's to rewrite.
	assert.Equal(t, "--bind", bindMode(args, reflogPrefix), "own reflog dir writable")
	assert.Equal(t, "", bindMode(args, filepath.Join(g, "logs")), "the whole logs tree is NOT writable")
	assert.Equal(t, "", bindMode(args, filepath.Join(g, "logs", "refs", "heads", "ennote")), "a sibling namespace is not writable")
	assert.Equal(t, "--bind", bindMode(args, admin), "own worktree admin writable")
	// The object store stays writable (a commit writes loose objects) but its
	// control files do not: an alternates file redirects lookups for the whole
	// canonical repository and would persist after the sandbox exits.
	for _, name := range []string{"alternates", "http-alternates"} {
		masked := filepath.Join(g, "objects", "info", name)
		assert.Equal(t, "--ro-bind", bindMode(args, masked), "%s must be masked read-only", name)
	}
	// Canonical config/hooks/packed-refs and other branches must NOT be
	// writable: they carry no rw overlay and inherit the read-only git dir.
	assert.NotEqual(t, "--bind", bindMode(args, filepath.Join(g, "config")))
	assert.NotEqual(t, "--bind", bindMode(args, filepath.Join(g, "hooks")))
	assert.NotEqual(t, "--bind", bindMode(args, filepath.Join(g, "packed-refs")))
	assert.NotEqual(t, "--bind", bindMode(args, filepath.Join(g, "refs", "heads", "main")))
	// The .ennote mask still applies on the worktree root.
	assert.Equal(t, "--tmpfs", bindModeTmpfs(args, "/workspace/.ennote"))
}

// A repository with core.logAllRefUpdates=false (or a pruned .git) has no
// logs dir; bwrap --bind requires an existing source, so binding it
// unconditionally would fail every sandboxed command with an opaque bwrap
// error. Missing objects/logs dirs must simply be skipped.
func TestBubblewrapWorktreeSkipsMissingGitSubdirs(t *testing.T) {
	wtRoot := t.TempDir()
	jail, err := NewJail(wtRoot)
	require.NoError(t, err)
	g := filepath.Join(t.TempDir(), ".git")
	refPrefix := filepath.Join(g, "refs", "heads", "ennote", "flow", "task")
	admin := filepath.Join(g, "worktrees", "flow-task")
	// Only ref prefix and admin exist; objects and logs are absent.
	for _, dir := range []string{refPrefix, admin} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	manager := &Manager{
		Jail: jail,
		Mode: SandboxBubblewrap,
		Worktree: &WorktreeMount{
			CommonDir:    g,
			RefPrefixDir: refPrefix,
			AdminDir:     admin,
		},
	}

	args := buildBwrapArgs(manager)
	assert.Equal(t, "", bindMode(args, filepath.Join(g, "objects")), "missing objects dir must not be bound")
	assert.Equal(t, "", bindMode(args, filepath.Join(g, "logs")), "missing logs dir must not be bound")
	// The remaining binds are unchanged.
	assert.Equal(t, "--ro-bind", bindMode(args, g))
	assert.Equal(t, "--bind", bindMode(args, refPrefix))
	assert.Equal(t, "--bind", bindMode(args, admin))
}

// Read-only commands (git status/diff/log with --no-optional-locks) must not
// receive writable git subpath binds: "read-only tool cannot write the repo"
// has to hold at the sandbox boundary, not only via the tool-layer whitelist.
func TestBubblewrapWorktreeReadOnlyDropsWritableGitBinds(t *testing.T) {
	wtRoot := t.TempDir()
	jail, err := NewJail(wtRoot)
	require.NoError(t, err)
	g := filepath.Join(t.TempDir(), ".git")
	refPrefix := filepath.Join(g, "refs", "heads", "ennote", "flow", "task")
	admin := filepath.Join(g, "worktrees", "flow-task")
	for _, dir := range []string{filepath.Join(g, "objects"), filepath.Join(g, "logs"), refPrefix, admin} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	manager := &Manager{
		Jail: jail,
		Mode: SandboxBubblewrap,
		Worktree: &WorktreeMount{
			CommonDir:    g,
			RefPrefixDir: refPrefix,
			AdminDir:     admin,
		},
	}

	args := buildBwrapArgsMode(manager, true)
	assert.Equal(t, "--ro-bind", bindMode(args, "/workspace"))
	assert.Equal(t, "--ro-bind", bindMode(args, g))
	for _, dest := range []string{
		filepath.Join(g, "objects"), filepath.Join(g, "logs"),
		filepath.Join(g, "objects", "info", "alternates"), refPrefix, admin,
	} {
		assert.NotEqual(t, "--bind", bindMode(args, dest), "read-only mode must keep %s read-only", dest)
	}
}

func TestBubblewrapNoWorktreeKeepsSingleBind(t *testing.T) {
	manager, err := NewManager(t.TempDir(), t.TempDir(), "", SandboxBubblewrap)
	require.NoError(t, err)
	args := buildBwrapArgs(manager)
	assert.Nil(t, manager.Worktree)
	// No git-dir binds when isolation is off.
	for _, a := range args {
		assert.NotContains(t, a, "/objects")
	}
	assert.Equal(t, "--bind", bindMode(args, "/workspace"))
}

func bindModeTmpfs(args []string, dest string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--tmpfs" && args[i+1] == dest {
			return "--tmpfs"
		}
	}
	return ""
}

// bindSource returns the host source of the last bind for dest, or "" when the
// path is not bound. bindMode alone cannot show that an absent path was masked
// with /dev/null rather than left unbound (and therefore creatable).
func bindSource(args []string, dest string) string {
	source := ""
	for i := 0; i+2 < len(args); i++ {
		if (args[i] == "--bind" || args[i] == "--ro-bind") && args[i+2] == dest {
			source = args[i+1]
		}
	}
	return source
}

// gitExecutionSurfaceNames are the planting points for attribute-driven drivers:
// a driver needs a config entry AND an attributes file. info is bound as a whole
// directory rather than info/attributes as a file, so the agent can neither write
// nor create the attributes file. The working-tree .gitattributes stays writable —
// it is tracked content, and without the config half it is inert.
var gitExecutionSurfaceNames = []string{"config", "hooks", "info"}

func TestBubblewrapDefaultWorkspaceMasksGitExecutionSurface(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "hooks"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "info"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "config"), []byte(""), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "info", "exclude"), []byte(""), 0o644))
	manager, err := NewManager(root, t.TempDir(), "", SandboxBubblewrap)
	require.NoError(t, err)

	args := buildBwrapArgs(manager)
	// The self-bind is what stops `mv .git .git-old` from replacing the whole
	// directory out from under the read-only overlays: rename acts on the
	// writable parent, so the overlays alone do not close it.
	assert.Equal(t, "--bind", bindMode(args, "/workspace/.git"), ".git must be a mount point yet stay writable")
	assert.Equal(t, gitDir, bindSource(args, "/workspace/.git"))
	for _, name := range gitExecutionSurfaceNames {
		dest := "/workspace/.git/" + name
		assert.Equal(t, "--ro-bind", bindMode(args, dest), "%s must be read-only", name)
		assert.Equal(t, filepath.Join(gitDir, name), bindSource(args, dest))
	}
	// A commit creates index.lock and COMMIT_EDITMSG directly in .git, so the
	// directory itself must not be narrowed to read-only.
	assert.Equal(t, "--bind", bindMode(args, "/workspace"))
}

func TestBubblewrapMasksAbsentGitExecutionPaths(t *testing.T) {
	root := t.TempDir()
	// A repository with no hooks dir and no info/attributes: leaving them unbound
	// would let the agent create them, which is the hole the mask exists to close.
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	manager, err := NewManager(root, t.TempDir(), "", SandboxBubblewrap)
	require.NoError(t, err)

	args := buildBwrapArgs(manager)
	for _, name := range gitExecutionSurfaceNames {
		dest := "/workspace/.git/" + name
		assert.Equal(t, "--ro-bind", bindMode(args, dest), "%s must still be masked", name)
		assert.Equal(t, "/dev/null", bindSource(args, dest), "an absent %s must be masked, not left creatable", name)
	}
}

func TestBubblewrapSkipsGitSurfaceWhenNotADirectory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{"non-git workspace", func(t *testing.T, root string) {}},
		{".git is a file (linked worktree or submodule)", func(t *testing.T, root string) {
			require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			manager, err := NewManager(root, t.TempDir(), "", SandboxBubblewrap)
			require.NoError(t, err)
			args := buildBwrapArgs(manager)
			assert.Equal(t, "", bindMode(args, "/workspace/.git"))
			for _, name := range gitExecutionSurfaceNames {
				assert.Equal(t, "", bindMode(args, "/workspace/.git/"+name))
			}
		})
	}
}

// A read-only workspace is already read-only throughout, so the writable self-bind
// must NOT be added: it would hand inspection tools a writable .git.
func TestBubblewrapReadOnlyWorkspaceAddsNoWritableGitBind(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o755))
	manager, err := NewManager(root, t.TempDir(), "", SandboxBubblewrap)
	require.NoError(t, err)

	args := buildBwrapArgsMode(manager, true)
	assert.Equal(t, "--ro-bind", bindMode(args, "/workspace"))
	assert.Equal(t, "", bindMode(args, "/workspace/.git"))
	for _, name := range gitExecutionSurfaceNames {
		assert.Equal(t, "", bindMode(args, "/workspace/.git/"+name))
	}
}

// The worktree path narrows the shared git dir itself, so the default-workspace
// overlays must not also fire there.
func TestBubblewrapWorktreePathSkipsDefaultGitSurface(t *testing.T) {
	wtRoot := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(wtRoot, ".git"), 0o755))
	jail, err := NewJail(wtRoot)
	require.NoError(t, err)
	g := filepath.Join(t.TempDir(), ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(g, "objects"), 0o755))
	manager := &Manager{Jail: jail, Mode: SandboxBubblewrap, Worktree: &WorktreeMount{CommonDir: g}}

	args := buildBwrapArgs(manager)
	assert.Equal(t, "", bindMode(args, "/workspace/.git"))
	assert.Equal(t, "--ro-bind", bindMode(args, g), "the worktree narrowing still applies")
}

// The reflog dir is normally present (the branch that owns it exists), but a
// repository whose reflog was created without the branch's fan-out directory
// still needs a writable ancestor: narrowing must not turn a committable
// worktree into one where every ref update is refused.
func TestWritableRefLogDirWalksToExistingAncestor(t *testing.T) {
	g := filepath.Join(t.TempDir(), ".git")
	limit := filepath.Join(g, "logs", "refs", "heads")
	prefix := filepath.Join(limit, "ennote", "flow", "task")
	assert.Equal(t, "", writableRefLogDir(g, prefix), "no logs tree at all: no writable reflog dir")

	require.NoError(t, os.MkdirAll(limit, 0o755))
	assert.Equal(t, limit, writableRefLogDir(g, prefix), "falls back to logs/refs/heads, never to logs/ itself")

	require.NoError(t, os.MkdirAll(filepath.Join(limit, "ennote", "flow"), 0o755))
	assert.Equal(t, filepath.Join(limit, "ennote", "flow"), writableRefLogDir(g, prefix))

	require.NoError(t, os.MkdirAll(prefix, 0o755))
	assert.Equal(t, prefix, writableRefLogDir(g, prefix), "the exact branch dir wins")

	// A path outside logs/refs/heads is never returned, whatever exists.
	outside := filepath.Join(g, "refs", "heads", "ennote")
	require.NoError(t, os.MkdirAll(outside, 0o755))
	assert.Equal(t, "", writableRefLogDir(g, outside))
	assert.Equal(t, "", writableRefLogDir(g, ""))
}

// A stale mask file with content must never be bound as alternates: it would
// point the sandboxed git at another object store. Only a zero-byte file is a
// valid mask; anything else falls back to /dev/null.
func TestBubblewrapIgnoresNonEmptyAlternatesMask(t *testing.T) {
	wtRoot := t.TempDir()
	jail, err := NewJail(wtRoot)
	require.NoError(t, err)
	g := filepath.Join(t.TempDir(), ".git")
	flowRun := filepath.Join("ennote", "flow", "task")
	refPrefix := filepath.Join(g, "refs", "heads", flowRun)
	reflogPrefix := filepath.Join(g, "logs", "refs", "heads", flowRun)
	admin := filepath.Join(g, "worktrees", "flow-task")
	for _, dir := range []string{filepath.Join(g, "objects", "info"), reflogPrefix, refPrefix, admin} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	mask := filepath.Join(admin, "info", "ennote-empty")
	require.NoError(t, os.MkdirAll(filepath.Dir(mask), 0o755))
	require.NoError(t, os.WriteFile(mask, []byte("/tmp/other-objects\n"), 0o600))

	manager := &Manager{
		Jail: jail, Mode: SandboxBubblewrap,
		Worktree: &WorktreeMount{
			CommonDir: g, RefPrefixDir: refPrefix, RefLogPrefixDir: reflogPrefix,
			AlternatesMask: mask, AdminDir: admin,
		},
	}
	args := buildBwrapArgs(manager)
	masked := filepath.Join(g, "objects", "info", "alternates")
	var source string
	for i := 0; i+2 < len(args); i++ {
		if args[i] == "--ro-bind" && args[i+2] == masked {
			source = args[i+1]
		}
	}
	require.NotEmpty(t, source, "alternates must be masked")
	assert.Equal(t, "/dev/null", source, "a mask with content must not be used as the alternates source")
}

// WorktreeMountFor must truncate (not just create) the mask: a leftover from an
// older release or a hand edit would otherwise inject alternates.
func TestWorktreeMountForTruncatesStaleMask(t *testing.T) {
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	wt := filepath.Join(t.TempDir(), "wt")
	branch := "ennote/flow-1/producer/task"
	require.NoError(t, AddWorktree(canonical, wt, branch, base))
	admin, _, err := resolveGitDirs(wt)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(admin, "info"), 0o700))
	mask := filepath.Join(admin, "info", "ennote-empty")
	require.NoError(t, os.WriteFile(mask, []byte("/etc/passwd\n"), 0o600))

	mount, err := WorktreeMountFor(wt, branch)
	require.NoError(t, err)
	info, err := os.Stat(mount.AlternatesMask)
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size(), "the mask must be emptied, not merely created")
}
