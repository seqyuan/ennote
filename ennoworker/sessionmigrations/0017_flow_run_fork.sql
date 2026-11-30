-- Graph-level Run fork/replay needs the lineage of a forked meta-Run.
--
-- A fork creates a NEW run from a terminal run's checkpoint: the completed
-- transitive ancestors of the fork point are copied (not re-run) and the rest
-- replay, using the same frozen revision and inputs. The old run stays read-only
-- so the audit chain is never polluted. These two nullable columns record where
-- a forked run came from; a run that was not forked reads NULL ("no lineage"),
-- so every pre-existing row is indistinguishable from before the feature.
--
-- forked_from_run_id is the source meta-Run id; forked_from_task is the task
-- handle the fork replayed FROM (inclusive). Lineage is display + provenance
-- only: it never participates in cancel propagation or usage settlement (the
-- copied nodes carry no child run ids of the source).
ALTER TABLE run_agent_flow ADD COLUMN forked_from_run_id TEXT;
ALTER TABLE run_agent_flow ADD COLUMN forked_from_task TEXT;