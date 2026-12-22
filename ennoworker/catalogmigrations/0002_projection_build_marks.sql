-- Per-session build marks: the projection_revision (and source schema version)
-- a session's owner/attention/usage projections were last derived at. Rebuild
-- compares the session's live counter against this mark and skips unchanged
-- sessions entirely. The mark is written in the SAME transaction as the catalog
-- rows it describes, and only after the usage database committed, so a crash
-- between the two databases re-derives the session instead of skipping it.
CREATE TABLE IF NOT EXISTS projection_build_marks (
    session_id            TEXT PRIMARY KEY,
    revision              INTEGER NOT NULL,
    source_schema_version INTEGER NOT NULL,
    built_at              TEXT NOT NULL
);
