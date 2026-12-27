-- External task adapters: every task records where it came from.
-- Regular API tasks keep source='api' and NULL external_id; adapter tasks are
-- deduplicated per (workspace, source, external_id).

ALTER TABLE tasks ADD COLUMN source text NOT NULL DEFAULT 'api';
ALTER TABLE tasks ADD COLUMN external_id text;
ALTER TABLE tasks ADD COLUMN external_url text;
ALTER TABLE tasks ADD COLUMN external_metadata jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE UNIQUE INDEX tasks_external_identity_idx
  ON tasks (workspace_id, source, external_id)
  WHERE external_id IS NOT NULL;

CREATE INDEX tasks_source_idx ON tasks (workspace_id, source, external_id);
