CREATE TABLE chats (
  id          TEXT PRIMARY KEY,
  workflow_run_id TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  data        TEXT NOT NULL
);
CREATE INDEX chats_workflow_run ON chats (workflow_run_id, updated_at);
CREATE INDEX chats_updated ON chats (updated_at);
