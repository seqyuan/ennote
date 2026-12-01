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

	args := buildBwrapArgs(manager)
	assert.Equal(t, "--bind", bindMode(args, "/workspace"), "worktree root is the writable workspace")
	assert.Equal(t, "--ro-bind", bindMode(args, g), "shared git dir is read-only")
	assert.Equal(t, "--bind", bindMode(args, filepath.Join(g, "objects")), "object store writable")
	assert.Equal(t, "--ro-bind", bindMode(args, filepath.Join(g, "refs")), "refs read-only overall")
	assert.Equal(t, "--bind", bindMode(args, refPrefix), "own ref prefix dir writable")
	assert.Equal(t, "--bind", bindMode(args, filepath.Join(g, "logs")), "reflogs writable")
	assert.Equal(t, "--bind", bindMode(args, admin), "own worktree admin writable")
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
	for _, dest := range []string{filepath.Join(g, "objects"), filepath.Join(g, "logs"), refPrefix, admin} {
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
