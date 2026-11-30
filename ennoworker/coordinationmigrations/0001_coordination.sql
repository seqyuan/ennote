CREATE TABLE commitments (
  id                TEXT PRIMARY KEY,
  project_id        TEXT,
  session_id        TEXT NOT NULL,
  title             TEXT NOT NULL,
  acceptance        TEXT NOT NULL,
  acceptance_digest TEXT NOT NULL,
  state             TEXT NOT NULL CHECK (state IN ('proposed','accepted','dropped','closed')),
  evidence          TEXT NOT NULL DEFAULT '{}',
  created_at        TEXT NOT NULL,
  closed_at         TEXT
);
CREATE INDEX idx_commitments_project ON commitments(project_id);
CREATE INDEX idx_commitments_state   ON commitments(state);

CREATE TABLE assignments (
  id            TEXT PRIMARY KEY,
  commitment_id TEXT NOT NULL REFERENCES commitments(id),
  project_id    TEXT NOT NULL,
  session_id    TEXT NOT NULL,
  goal          TEXT NOT NULL,
  acceptance    TEXT NOT NULL,
  budget        TEXT NOT NULL DEFAULT '{}',
  lease_id      TEXT REFERENCES leases(id),
  target_kind   TEXT NOT NULL CHECK (target_kind IN ('run','flow','delegation')),
  target_id     TEXT NOT NULL,
  placement     TEXT NOT NULL DEFAULT 'local' CHECK (placement IN ('local')),
  created_at    TEXT NOT NULL
);
CREATE INDEX idx_assignments_commitment ON assignments(commitment_id);
CREATE INDEX idx_assignments_project    ON assignments(project_id);

CREATE TABLE leases (
  id              TEXT PRIMARY KEY,
  assignment_id   TEXT NOT NULL REFERENCES assignments(id),
  source          TEXT NOT NULL,
  scope           TEXT NOT NULL,
  expires_at      TEXT NOT NULL,
  revocable_epoch INTEGER NOT NULL,
  revoked_at      TEXT,
  provenance      TEXT NOT NULL,
  created_at      TEXT NOT NULL
);
CREATE INDEX idx_leases_assignment ON leases(assignment_id);