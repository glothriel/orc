CREATE TABLE definitions (
  seq  INTEGER PRIMARY KEY AUTOINCREMENT,
  hash TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  data TEXT NOT NULL
);
CREATE INDEX definitions_name ON definitions (name, seq);

CREATE TABLE instances (
  id          TEXT PRIMARY KEY,
  definition  TEXT NOT NULL,
  parent_id   TEXT NOT NULL,
  subject     TEXT NOT NULL,
  status      TEXT NOT NULL,
  data        TEXT NOT NULL
);
CREATE INDEX instances_parent ON instances (parent_id);
CREATE INDEX instances_active ON instances (definition, subject, status);

CREATE TABLE instance_states (
  instance_id TEXT PRIMARY KEY,
  data        TEXT NOT NULL
);

CREATE TABLE node_runs (
  instance_id TEXT NOT NULL,
  node_id     TEXT NOT NULL,
  visit       INTEGER NOT NULL,
  started_at  TEXT NOT NULL,
  data        TEXT NOT NULL,
  PRIMARY KEY (instance_id, node_id, visit)
);

CREATE TABLE map_expansions (
  instance_id TEXT NOT NULL,
  node_id     TEXT NOT NULL,
  data        TEXT NOT NULL,
  PRIMARY KEY (instance_id, node_id)
);

CREATE TABLE jobs (
  seq      INTEGER PRIMARY KEY AUTOINCREMENT,
  id       TEXT NOT NULL UNIQUE,
  edge     TEXT NOT NULL,
  finished INTEGER NOT NULL DEFAULT 0,
  data     TEXT NOT NULL
);
CREATE INDEX jobs_unfinished ON jobs (edge, finished);

CREATE TABLE job_events (
  job_id TEXT NOT NULL,
  seq    INTEGER NOT NULL,
  data   TEXT NOT NULL,
  PRIMARY KEY (job_id, seq)
);

CREATE TABLE affinity (
  instance_id TEXT NOT NULL,
  repo        TEXT NOT NULL,
  edge        TEXT NOT NULL,
  PRIMARY KEY (instance_id, repo)
);
