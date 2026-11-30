-- Goal evaluator shadow slice (Stage 1) management-plane columns. 0001 is pinned
-- by checksum and is never edited; this is an ordinary incremental migration.
-- These are management decisions/metrics, not execution facts: last_eval is the
-- evaluator's only persisted output, eval_* bound the per-goal-revision token
-- ceiling. The continuation counters (cont_spent / breaker) are Stage 2.
ALTER TABLE commitments ADD COLUMN auto_continuation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE commitments ADD COLUMN last_eval TEXT;
ALTER TABLE commitments ADD COLUMN eval_goal_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE commitments ADD COLUMN eval_tokens_spent INTEGER NOT NULL DEFAULT 0;