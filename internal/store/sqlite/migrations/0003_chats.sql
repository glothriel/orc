CREATE TABLE chats (
  id          TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  data        TEXT NOT NULL
);
CREATE INDEX chats_instance ON chats (instance_id, updated_at);
CREATE INDEX chats_updated ON chats (updated_at);
