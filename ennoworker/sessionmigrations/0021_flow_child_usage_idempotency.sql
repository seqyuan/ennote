-- Billing a child's spend into its flow's ledger must happen exactly once. It used
-- to be a bare increment before the checkpoint CAS, so a crash between the
-- increment and the checkpoint commit replayed as a second charge: recovery saw
-- the node still running, folded the same terminal child again, and billed it
-- twice. A lost CAS did the same across orchestrators.
--
-- flow_child_usage is the idempotency record: one row per (flow, child) billed.
-- Claiming it and incrementing the ledger share one transaction, so a replay finds
-- the row present and adds nothing.
--
-- Deliberately NOT a column on run_budgets, which would mirror root_reconciled_at:
-- that couples flow billing to the delegation substrate's rows existing. The child
-- provider is a seam, and a provider that does not reserve a budget row (the
-- orchestration E2E seam does not) must still be billable exactly once. This table
-- has no foreign key for the same reason — it records what the ledger did, not what
-- the child substrate happens to hold.
CREATE TABLE flow_child_usage (
    flow_run_id  TEXT NOT NULL,
    child_run_id TEXT NOT NULL,
    tokens       INTEGER NOT NULL,
    folded_at    TEXT NOT NULL,
    PRIMARY KEY (flow_run_id, child_run_id)
);

-- One narrow upgrade window is accepted rather than guessed at. A child whose node
-- is already completed is never re-folded (recovery only handles nodes left
-- running), so it cannot be charged twice. A child whose node is still running may
-- or may not have been billed by the old path — the crash window this table closes
-- is exactly the case where it was — and that state is indistinguishable from "not
-- yet billed". A run caught in that window at upgrade time can be charged once more.
-- Backfilling would mean guessing, and guessing is what produced the double charge.