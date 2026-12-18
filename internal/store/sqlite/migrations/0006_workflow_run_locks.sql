-- One row per lock key of a trigger and workflow: the workflow run that holds it.
-- claimed_at is Unix nanoseconds.
CREATE TABLE workflow_run_locks (
  workflow        TEXT NOT NULL,
  lock_key        TEXT NOT NULL,
  workflow_run_id TEXT NOT NULL,
  claimed_at      INTEGER NOT NULL,
  PRIMARY KEY (workflow, lock_key)
);
