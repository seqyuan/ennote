-- Worktree isolation needs the durable execution facts of a writer task's
-- linked worktree in TWO places:
--
-- run_agent_flow_nodes.worktree_json is the orchestrator's fact: which worktree
-- root/branch/base commit a dispatched writer owns, so settlement can merge the
-- branch back and recovery can reconcile orphaned worktrees after a crash.
--
-- delegation_items.worktree_json carries the same fact to the child Run's
-- executor: a delegated child re-resolves its workspace at execution time, so
-- the worktree assignment must live on the delegation substrate the executor
-- already reads (alongside assignment_json / hero_meta_json), not in process
-- memory that a restart would lose.
--
-- Both are NOT NULL DEFAULT '' (empty = "no worktree, shared canonical
-- workspace"), so every pre-existing row reads as the non-isolated path and
-- the Go layer scans them unconditionally.
ALTER TABLE run_agent_flow_nodes ADD COLUMN worktree_json TEXT NOT NULL DEFAULT '';
ALTER TABLE delegation_items ADD COLUMN worktree_json TEXT NOT NULL DEFAULT '';