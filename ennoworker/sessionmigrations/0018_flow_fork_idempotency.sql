-- Idempotency-Key for graph run fork: a client retry with the same key must
-- return the ORIGINAL forked run, not create a duplicate.
--
-- The key is scoped to the source run: the partial unique index only covers
-- rows that carry a key, so keyless forks (and every pre-existing row, which
-- reads NULL) keep the documented "concurrent forks are independent" behavior.
-- The same key on a different source run is a different fork.
ALTER TABLE run_agent_flow ADD COLUMN idempotency_key TEXT;
CREATE UNIQUE INDEX idx_run_agent_flow_fork_idempotency
    ON run_agent_flow(forked_from_run_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;