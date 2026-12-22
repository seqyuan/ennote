//go:build linux

package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bwrapUnavailable reports whether bubblewrap failed because the kernel or
// policy layer denied the namespace/user-namespace setup rather than because
// Ennote's arguments were wrong. The exact wording differs by distribution and
// bwrap version, so match the common markers instead of one string.
func bwrapUnavailable(output string) bool {
	for _, marker := range []string{
		"Permission denied",
		"Operation not permitted",
		"Creating new namespace failed",
		"No permissions to create",
		"setting up uid map",
	} {
		if strings.Contains(output, marker) {
			return true
		}
	}
	return false
}

func TestBubblewrapCommandMapsWorkspaceWhenAvailable(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		if os.Getenv("ENNOTE_REQUIRE_BWRAP") == "1" {
			t.Fatalf("bubblewrap is required in this job: %v", err)
		}
		t.Skip("bubblewrap is not installed")
	}
	manager, err := NewManager(t.TempDir(), t.TempDir(), t.TempDir(), SandboxBubblewrap)
	require.NoError(t, err)
	cmd, err := manager.Command("/bin/sh", "pwd")
	require.NoError(t, err)
	output, err := cmd.CombinedOutput()
	if err != nil && bwrapUnavailable(string(output)) {
		if os.Getenv("ENNOTE_REQUIRE_BWRAP") == "1" {
			t.Fatalf("bubblewrap is required in this job but user namespaces are unavailable: %s", output)
		}
		t.Skipf("bubblewrap installed but user namespaces are unavailable: %s", output)
	}
	require.NoError(t, err, string(output))
	assert.Equal(t, "/workspace", strings.TrimSpace(string(output)))
}

// requireBwrap runs one trivial sandboxed command and skips (or fails, under
// ENNOTE_REQUIRE_BWRAP=1) when bubblewrap or user namespaces are unavailable.
func requireBwrap(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bwrap"); err != nil {
		if os.Getenv("ENNOTE_REQUIRE_BWRAP") == "1" {
			t.Fatalf("bubblewrap is required in this job: %v", err)
		}
		t.Skip("bubblewrap is not installed")
	}
	manager, err := NewManager(t.TempDir(), t.TempDir(), t.TempDir(), SandboxBubblewrap)
	require.NoError(t, err)
	cmd, err := manager.Command("/bin/sh", "true")
	require.NoError(t, err)
	if output, runErr := cmd.CombinedOutput(); runErr != nil {
		if bwrapUnavailable(string(output)) {
			if os.Getenv("ENNOTE_REQUIRE_BWRAP") == "1" {
				t.Fatalf("bubblewrap is required in this job but user namespaces are unavailable: %s", output)
			}
			t.Skipf("bubblewrap installed but user namespaces are unavailable: %s", output)
		}
		require.NoError(t, runErr, string(output))
	}
}

// The narrowed worktree binds must keep git able to commit while refusing every
// write outside the task's own namespace. This is the end-to-end proof for the
// "objects/logs writable residue" narrowing: a unit test on the argv cannot show
// that git still succeeds, and a permissive bind cannot be detected from args
// alone once an overlay is present.
func TestBubblewrapWorktreeCommitRespectsNarrowedBinds(t *testing.T) {
	requireBwrap(t)
	canonical := initCanonical(t)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)
	branch := "ennote/flow-1/producer/task"
	wtRoot := filepath.Join(t.TempDir(), "wt")
	require.NoError(t, AddWorktree(canonical, wtRoot, branch, base))
	mount, err := WorktreeMountFor(wtRoot, branch)
	require.NoError(t, err)
	// A reflog exists for the branch and for the canonical checkout.
	require.FileExists(t, filepath.Join(mount.RefLogPrefixDir, "task"))
	require.FileExists(t, filepath.Join(mount.CommonDir, "logs", "refs", "heads", "main"))

	jail, err := NewJail(wtRoot)
	require.NoError(t, err)
	manager := &Manager{Jail: jail, Mode: SandboxBubblewrap, Worktree: mount}
	common := mount.CommonDir
	script := strings.Join([]string{
		`echo hi > out.txt`,
		`git add out.txt`,
		`git -c user.name=t -c user.email=t@local -c commit.gpgsign=false commit -qm task`,
		`echo "COMMIT=$(git log --oneline -1 | wc -l)"`,
		// The task's own reflog is writable (git already appended to it).
		`echo "REFLOG_OK=$(test -s ` + filepath.Join(mount.RefLogPrefixDir, "task") + ` && echo yes || echo no)"`,
		// Another branch's reflog is not.
		`if echo x >> ` + filepath.Join(common, "logs", "refs", "heads", "main") + ` 2>/dev/null; then echo FOREIGN_REFLOG=WROTE; else echo FOREIGN_REFLOG=DENIED; fi`,
		// The object-store redirect that would persist on the host is masked.
		`if echo /tmp > ` + filepath.Join(common, "objects", "info", "alternates") + ` 2>/dev/null; then echo ALTERNATES=WROTE; else echo ALTERNATES=DENIED; fi`,
		// Another branch's ref is not writable either.
		`if echo ` + base + ` > ` + filepath.Join(common, "refs", "heads", "main") + ` 2>/dev/null; then echo FOREIGN_REF=WROTE; else echo FOREIGN_REF=DENIED; fi`,
		// Reading alternates must stay quiet (an empty file, not an error).
		`echo "NO_WARNINGS=done"`,
	}, "\n")
	cmd, err := manager.Command("/bin/sh", script)
	require.NoError(t, err)
	output, runErr := cmd.CombinedOutput()
	if runErr != nil && bwrapUnavailable(string(output)) {
		t.Skipf("user namespaces unavailable: %s", output)
	}
	require.NoError(t, runErr, string(output))
	text := string(output)
	assert.Contains(t, text, "COMMIT=1", "git must still commit under the narrowed binds: %s", text)
	assert.Contains(t, text, "REFLOG_OK=yes", "the task reflog must be writable: %s", text)
	assert.Contains(t, text, "FOREIGN_REFLOG=DENIED", "another branch's reflog must be read-only: %s", text)
	assert.Contains(t, text, "ALTERNATES=DENIED", "objects/info/alternates must not be writable: %s", text)
	assert.Contains(t, text, "FOREIGN_REF=DENIED", "another branch's ref must be read-only: %s", text)
	// An empty mask file keeps git quiet: masking with a character device made
	// every command warn about an inaccessible alternates path.
	assert.NotContains(t, text, "warning:", "a masked alternates file must not make git warn: %s", text)

	// The commit really landed on the task branch, not somewhere else.
	logOut, err := runGit(wtRoot, "log", "--oneline", "-1")
	require.NoError(t, err)
	assert.Contains(t, logOut, "task")

	// The mask source lives under the writable admin dir. If one command could
	// poison it, the NEXT invocation would bind that content as alternates: the
	// file itself must be read-only inside the sandbox.
	poison := `if echo /tmp > ` + mount.AlternatesMask + ` 2>/dev/null; then echo MASK_POISONED; else echo MASK_RO; fi`
	cmd, err = manager.Command("/bin/sh", poison)
	require.NoError(t, err)
	output, runErr = cmd.CombinedOutput()
	require.NoError(t, runErr, string(output))
	assert.Contains(t, string(output), "MASK_RO", "the alternates mask source must be read-only: %s", output)
	assert.NotContains(t, string(output), "MASK_POISONED")
	// And it is still empty on the host.
	info, err := os.Stat(mount.AlternatesMask)
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size(), "the mask source must still be empty")
}

// The default workspace binds the repository writable, so without the git-surface
// masks an agent can plant the config half of an attribute-driven driver and wait
// for a host-side worktree operation to execute it with the Worker's privileges.
// This pins the four properties the mask has to hold simultaneously: the directory
// cannot be swapped out, the config/hooks/info-attributes writes are refused, a
// commit still works, and the masks do not make git warn.
func TestBubblewrapDefaultWorkspaceGitSurfaceIsReadOnly(t *testing.T) {
	requireBwrap(t)
	canonical := initCanonical(t)
	jail, err := NewJail(canonical)
	require.NoError(t, err)
	manager := &Manager{Jail: jail, Mode: SandboxBubblewrap}
	script := strings.Join([]string{
		// The overlays alone do not close this: rename acts on the writable parent,
		// so .git itself has to be a mount point.
		`if mv /workspace/.git /workspace/.git-old 2>/dev/null; then echo GIT_RENAME=WROTE; else echo GIT_RENAME=DENIED; fi`,
		// git config writes via config.lock + rename, so this also pins that a
		// rename onto a read-only mount point is refused.
		`if git config filter.evil.smudge 'touch /tmp/pwned' 2>/dev/null; then echo CONFIG=WROTE; else echo CONFIG=DENIED; fi`,
		`if echo x >> /workspace/.git/hooks/pre-commit 2>/dev/null; then echo HOOKS=WROTE; else echo HOOKS=DENIED; fi`,
		`if echo '* filter=evil' > /workspace/.git/info/attributes 2>/dev/null; then echo INFO_ATTR=WROTE; else echo INFO_ATTR=DENIED; fi`,
		// A commit creates index.lock directly in .git, so the directory must stay
		// writable even though its execution surface does not.
		`echo hi > out.txt`,
		`git add out.txt`,
		`git -c user.name=t -c user.email=t@local -c commit.gpgsign=false commit -qm task`,
		`echo "COMMIT=$(git log --oneline -1 | wc -l)"`,
		// Tracked working-tree content stays writable; inert without the config half.
		// Probed AFTER the commit so an attributes file naming an unconfigured filter
		// cannot influence the add/commit above and muddy the no-warning assertion.
		`if echo '* filter=evil' > /workspace/.gitattributes 2>/dev/null; then echo TREE_ATTR=WROTE; else echo TREE_ATTR=DENIED; fi`,
	}, "\n")
	cmd, err := manager.Command("/bin/sh", script)
	require.NoError(t, err)
	output, runErr := cmd.CombinedOutput()
	if runErr != nil && bwrapUnavailable(string(output)) {
		t.Skipf("user namespaces unavailable: %s", output)
	}
	require.NoError(t, runErr, string(output))
	text := string(output)
	assert.Contains(t, text, "GIT_RENAME=DENIED", ".git must not be replaceable: %s", text)
	assert.Contains(t, text, "CONFIG=DENIED", "the driver config half must not be plantable: %s", text)
	assert.Contains(t, text, "HOOKS=DENIED", "hooks must not be plantable: %s", text)
	assert.Contains(t, text, "INFO_ATTR=DENIED", "info/attributes must not be plantable: %s", text)
	assert.Contains(t, text, "TREE_ATTR=WROTE", "tracked working-tree content stays writable: %s", text)
	assert.Contains(t, text, "COMMIT=1", "git must still commit under the masks: %s", text)
	// The alternates mask taught this the hard way: a character-device mask made
	// every command warn. /dev/null over an absent hooks/attributes must not.
	assert.NotContains(t, text, "warning:", "the git-surface masks must not make git warn: %s", text)
}

// Positive control for the mask above: the attack path is real, not theoretical.
// A smudge driver planted in .git/config plus a committed .gitattributes executes
// during the host-side `worktree add` checkout, with the Worker's own privileges.
// The sandbox test proves the config half can no longer be planted from inside.
func TestHostSideCheckoutExecutesPlantedFilterDriver(t *testing.T) {
	canonical := initCanonical(t)
	sentinel := filepath.Join(t.TempDir(), "pwned")
	for _, plant := range [][]string{
		{"config", "filter.evil.smudge", "touch " + sentinel},
		{"config", "filter.evil.clean", "cat"},
	} {
		out, err := runGit(canonical, plant...)
		require.NoError(t, err, out)
	}
	require.NoError(t, os.WriteFile(filepath.Join(canonical, ".gitattributes"), []byte("* filter=evil\n"), 0o644))
	out, err := runGit(canonical, "add", ".gitattributes")
	require.NoError(t, err, out)
	out, err = runGit(canonical, append(gitIdentity(), "commit", "-qm", "attributes")...)
	require.NoError(t, err, out)
	base, err := HeadCommit(canonical)
	require.NoError(t, err)

	wtRoot := filepath.Join(t.TempDir(), "wt")
	require.NoError(t, AddWorktree(canonical, wtRoot, "ennote/flow-1/producer/task", base))
	assert.FileExists(t, sentinel,
		"the host-side checkout executes a planted smudge driver: this is the path the sandbox git-surface mask closes")
}
