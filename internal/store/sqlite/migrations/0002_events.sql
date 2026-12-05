CREATE TABLE snapshots (
  source TEXT NOT NULL,
  kind   TEXT NOT NULL,
  id     TEXT NOT NULL,
  data   TEXT NOT NULL,
  PRIMARY KEY (source, kind, id)
);

CREATE TABLE inbox (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT,
  dedupe_key TEXT NOT NULL UNIQUE,
  at         TEXT NOT NULL,
  routed     INTEGER NOT NULL DEFAULT 0,
  data       TEXT NOT NULL
);
CREATE INDEX inbox_unrouted ON inbox (routed, seq);
CREATE INDEX inbox_at ON inbox (at, seq);

CREATE TABLE subscriptions (
  id          TEXT PRIMARY KEY,
  workflow_run_id TEXT NOT NULL,
  data        TEXT NOT NULL
);

CREATE TABLE subscription_types (
  subscription_id TEXT NOT NULL,
  type            TEXT NOT NULL,
  PRIMARY KEY (subscription_id, type)
);
CREATE INDEX subscription_types_type ON subscription_types (type);

CREATE TABLE cursors (
  name TEXT PRIMARY KEY,
  data TEXT NOT NULL
);
