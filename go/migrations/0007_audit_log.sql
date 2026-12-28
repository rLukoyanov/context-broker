-- Admin mutation audit log and retention support (FR-69).
-- Rows are written by the HTTP auth middleware for successful admin mutations
-- (POST/PUT/PATCH/DELETE); request bodies are never stored.

CREATE TABLE audit_log (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  actor_type text NOT NULL,
  actor_session_id text,
  method text NOT NULL,
  path text NOT NULL,
  action text NOT NULL,
  status integer NOT NULL,
  request_id text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_log_workspace_idx ON audit_log (workspace_id, created_at DESC, id DESC);
CREATE INDEX audit_log_created_idx ON audit_log (created_at);
