-- Pull adapters managed from the control plane / dashboard UI.
-- Static adapters from CB_ADAPTERS_FILE / CB_ADAPTERS_JSON continue to work;
-- these rows are polled by the same Manager (background sync) and can be
-- created, updated, enabled/disabled, run and deleted via /v1/adapters/pull.

CREATE TABLE pull_adapters (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  name text NOT NULL,
  type text NOT NULL DEFAULT 'http',
  pool_id text NOT NULL,
  url text NOT NULL,
  method text NOT NULL DEFAULT 'GET',
  headers jsonb NOT NULL DEFAULT '{}'::jsonb,
  body jsonb,
  interval_seconds integer NOT NULL DEFAULT 30,
  timeout_seconds integer NOT NULL DEFAULT 10,
  tasks_path text NOT NULL DEFAULT 'tasks',
  source text NOT NULL,
  field_map jsonb NOT NULL DEFAULT '{}'::jsonb,
  defaults jsonb NOT NULL DEFAULT '{}'::jsonb,
  enabled boolean NOT NULL DEFAULT true,
  revision integer NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, name)
);

CREATE INDEX pull_adapters_workspace_idx ON pull_adapters (workspace_id, name);
