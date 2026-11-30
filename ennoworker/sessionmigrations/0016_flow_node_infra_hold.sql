-- Infrastructure-failure hold needs the durable delay state of a task node.
--
-- A provider rate-limit or credential failure is not a verdict about the task's
-- product: re-dispatching immediately either hits the same limit again (burning
-- the retry budget for nothing) or keeps failing until the budget is spent. The
-- orchestrator instead HOLDS the node: it stays pending but is not dispatchable
-- until resume_at, and the delay does not spend a retry attempt. That state
-- cannot live only in the running process: a restart must still know when the
-- node may run again, how many holds it has already taken, and when the first
-- hold started, so the bounded-hold caps survive a crash instead of resetting.
--
-- resume_at / hold_started_at are nullable RFC3339Nano timestamps (NULL = "not
-- held" / "never held"); hold_reason and hold_count are NOT NULL with defaults
-- so every pre-existing row (and every node that never held) reads as "no hold",
-- and the Go layer scans them unconditionally on every node read.
ALTER TABLE run_agent_flow_nodes ADD COLUMN resume_at TEXT;
ALTER TABLE run_agent_flow_nodes ADD COLUMN hold_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE run_agent_flow_nodes ADD COLUMN hold_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_agent_flow_nodes ADD COLUMN hold_started_at TEXT;