package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/sessionstore"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
)

// staleWorktreeGrace is how long a worktree of a run the Worker has no record of
// must have been untouched before the startup pass may remove it. The run record
// is written before its worktree, so the window only exists for data restored
// out of order (a copied home, a session database restored later); an hour of
// quiet is far beyond any live provisioning.
const staleWorktreeGrace = time.Hour

// worktreeGCResult reports one startup collection pass.
type worktreeGCResult struct {
	Removed  int // worktree directories (or leftover plain directories) removed
	Branches int // worker branches deleted after their work was already merged
	Kept     int // worktrees left in place (evidence, live run, or unknown)
	Failed   int // removals attempted and refused
}

// gcStaleWorktrees collects worktrees left behind by flow runs that can no
// longer settle them: the run is terminal, its exit reconciliation never ran
// again, and the directory plus branch would otherwise outlive the install
// (plan §15 known limitation). Run once at startup, when this process owns no
// run yet, so the pass cannot race its own orchestrators.
//
// A worktree is removed only when every gate holds:
//  1. its run is known and terminal (a run the Worker has no record of is only
//     collected when the directory has been quiet for staleWorktreeGrace, and
//     never when it is still a git worktree — without a run there is no
//     canonical repository to verify a merge against);
//  2. the tree is clean, untracked files included — a dirty worktree may be the
//     only surviving evidence of a failed task;
//  3. every remaining branch in the run's namespace is already an ancestor of
//     canonical HEAD — merged work is in the user's history, so deleting the
//     branch loses nothing.
//
// Any failure to read the run states aborts the whole pass with an error and no
// deletion: acting on partial liveness knowledge is how a live run's worktree
// would be destroyed.
func gcStaleWorktrees(ctx context.Context, runs runStateProvider, sessions *sessionstore.Manager,
	projectFiles *projectstore.Store, homeDir string, now time.Time, grace time.Duration) (worktreeGCResult, error) {
	var result worktreeGCResult
	root := filepath.Join(homeDir, "runtime", "worktrees")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("list worktree root: %w", err)
	}
	if len(entries) == 0 {
		return result, nil
	}

	runSessions, states, err := runs.RunStates(ctx)
	if err != nil {
		return result, err
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		runID := entry.Name()
		runDir := filepath.Join(root, runID)
		state, known := states[runID]
		if known && !state.Terminal() {
			continue // the run may still be executing
		}
		if !known {
			info, statErr := entry.Info()
			if statErr != nil || now.Sub(info.ModTime()) < grace {
				continue // too new to call an orphan
			}
			// No run record: only a plain directory is collectable. A surviving
			// git worktree needs the merge gate below, which needs the canonical
			// repository the missing run would have pointed at.
			if plain := isPlainRunDir(runDir); plain {
				contained := countWorktreeDirs(runDir)
				if removeRunDir(runDir) {
					result.Removed += contained
				}
				continue
			}
			result.Kept++
			continue
		}

		canonicalRoot, err := flowCanonicalRoot(ctx, sessions, projectFiles, runSessions[runID])
		if err != nil {
			// Without the canonical repository neither commit gate can be verified.
			slog.Debug("worktree collection kept a run dir: canonical root unresolved",
				"run", runID, "error", err)
			result.Kept++
			continue
		}
		head, err := workspace.HeadCommit(canonicalRoot)
		if err != nil {
			slog.Debug("worktree collection kept a run dir: canonical HEAD unreadable",
				"run", runID, "error", err)
			result.Kept++
			continue
		}
		removed, branches, kept, failed := collectRunDir(canonicalRoot, head, runID, runDir)
		result.Removed += removed
		result.Branches += branches
		result.Kept += kept
		result.Failed += failed
	}
	return result, nil
}

// runStateProvider answers the collector's only database question: which
// meta-Runs exist, their state, and the Session that owns each. Faked in tests,
// where the interesting behaviour is the git gates.
type runStateProvider interface {
	RunStates(ctx context.Context) (map[string]string, map[string]domain.FlowState, error)
}

// sessionRunStates is the production provider: every meta-Run across the home.
// A session database that cannot be read aborts the pass: a run it holds would
// look unknown, and an unknown run is the one shape the grace gate would
// eventually allow removing.
type sessionRunStates struct{ sessions *sessionstore.Manager }

func (p sessionRunStates) RunStates(ctx context.Context) (map[string]string, map[string]domain.FlowState, error) {
	sessions := p.sessions
	ids, err := sessions.AllSessionIDs()
	if err != nil {
		return nil, nil, fmt.Errorf("list sessions for worktree collection: %w", err)
	}
	runSessions := make(map[string]string, len(ids))
	states := make(map[string]domain.FlowState, len(ids))
	for _, sessionID := range ids {
		db, err := sessions.OpenSession(ctx, sessionID)
		if err != nil {
			return nil, nil, fmt.Errorf("open session %s for worktree collection: %w", sessionID, err)
		}
		sessionStates, err := (&store.AgentFlowRunRepo{DB: db}).ListRunStates(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("list flow runs of session %s: %w", sessionID, err)
		}
		for runID, state := range sessionStates {
			runSessions[runID] = sessionID
			states[runID] = state
		}
	}
	return runSessions, states, nil
}

// collectRunDir applies the three gates to every worktree under one run
// directory and removes the run directory once nothing is left in it. The merge
// gate is computed once per run: removing a worktree directory does not change
// any branch, so every worktree in the run answers the same question.
func collectRunDir(canonicalRoot, head, runID, runDir string) (removed, branches, kept, failed int) {
	prefix := workspace.WorktreeNamespace + "/" + runID + "/"
	names, err := readDirNames(runDir)
	if err != nil {
		return 0, 0, 1, 0
	}
	merged := namespaceMerged(canonicalRoot, head, prefix)
	// Branches a kept worktree still has checked out: git itself refuses to
	// delete them, and counting that refusal as a failure would report a
	// problem on every startup for a deliberately retained worktree.
	checkedOut := map[string]bool{}
	live := 0
	for _, name := range names {
		wtDir := filepath.Join(runDir, name)
		if !workspace.IsGitRepo(wtDir) {
			if info, statErr := os.Stat(wtDir); statErr != nil || !info.IsDir() {
				continue
			}
			// A half-created directory (a provisioning run that failed after
			// creating it) holds nothing to protect once it is empty; anything
			// actually written into it stays for the author to inspect.
			if isEmptyDir(wtDir) {
				if err := os.Remove(wtDir); err == nil {
					removed++
					continue
				}
			}
			slog.Debug("worktree collection kept a non-git directory", "run", runID, "dir", wtDir)
			kept++
			live++
			continue
		}
		branch, branchErr := workspace.WorktreeBranch(wtDir)
		// A worktree this pass KEEPS still owns its branch: git refuses to delete
		// a checked-out branch, and counting that refusal as a failure would
		// report a problem on every startup for a deliberately retained worktree.
		keepBranch := func() {
			if branch != "" {
				checkedOut[branch] = true
			}
		}
		clean, err := workspace.WorktreeClean(wtDir)
		if err != nil || !clean {
			slog.Debug("worktree collection kept a worktree: local modifications or unreadable",
				"run", runID, "dir", wtDir, "error", err)
			keepBranch()
			kept++ // unreadable or dirty: potential evidence
			live++
			continue
		}
		// Defense in depth: the merge gate reasons over branches in the run
		// namespace, so the checkout itself must be one of them.
		if branchErr != nil || branch == "" || !strings.HasPrefix(branch, prefix) {
			slog.Debug("worktree collection kept a worktree: checkout outside the run namespace",
				"run", runID, "dir", wtDir, "branch", branch, "error", branchErr)
			keepBranch()
			kept++
			live++
			continue
		}
		if !merged {
			slog.Debug("worktree collection kept a worktree: branch not merged into HEAD",
				"run", runID, "dir", wtDir, "branch", branch)
			keepBranch()
			kept++ // unmerged work must never be discarded by a background pass
			live++
			continue
		}
		if err := workspace.RemoveWorktree(canonicalRoot, wtDir); err != nil {
			slog.Debug("worktree collection could not remove a worktree", "run", runID, "dir", wtDir, "error", err)
			keepBranch()
			kept++
			failed++
			live++
			continue
		}
		removed++
	}
	_ = workspace.PruneWorktrees(canonicalRoot)
	remaining, err := workspace.BranchesUnder(canonicalRoot, prefix)
	if err != nil {
		kept++
		return
	}
	for _, branch := range remaining {
		if checkedOut[branch] {
			continue
		}
		isMerged, mergeErr := workspace.BranchMergedInto(canonicalRoot, branch, head)
		if mergeErr != nil || !isMerged {
			kept++
			continue
		}
		if err := workspace.DeleteBranch(canonicalRoot, branch); err != nil {
			failed++
			continue
		}
		branches++
	}
	if live == 0 {
		_ = os.Remove(runDir)
	}
	return
}

// namespaceMerged reports whether every branch under prefix is already in head.
func namespaceMerged(canonicalRoot, head, prefix string) bool {
	branches, err := workspace.BranchesUnder(canonicalRoot, prefix)
	if err != nil {
		return false
	}
	for _, branch := range branches {
		merged, mergeErr := workspace.BranchMergedInto(canonicalRoot, branch, head)
		if mergeErr != nil || !merged {
			return false
		}
	}
	return true
}

// isPlainRunDir reports whether a run directory the Worker has no record of
// holds no git worktree, so nothing in it needs the merge gate.
func isPlainRunDir(runDir string) bool {
	names, err := readDirNames(runDir)
	if err != nil {
		return false
	}
	for _, name := range names {
		if workspace.IsGitRepo(filepath.Join(runDir, name)) {
			return false
		}
	}
	return true
}

func isEmptyDir(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

func removeRunDir(runDir string) bool {
	return os.RemoveAll(runDir) == nil
}

func countWorktreeDirs(runDir string) int {
	names, err := readDirNames(runDir)
	if err != nil {
		return 0
	}
	return len(names)
}

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// describe keeps a stable, greppable summary for the startup log.
func (r worktreeGCResult) describe() string {
	return strings.Join([]string{
		fmt.Sprintf("removed=%d", r.Removed),
		fmt.Sprintf("branches=%d", r.Branches),
		fmt.Sprintf("kept=%d", r.Kept),
		fmt.Sprintf("failed=%d", r.Failed),
	}, " ")
}
