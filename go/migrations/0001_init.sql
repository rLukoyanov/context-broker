-- Context Broker MVP schema
-- schema_migrations is created and managed by the Go migration runner (internal/db).

CREATE TABLE pools (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  enabled boolean NOT NULL DEFAULT true,
  allowed_capabilities jsonb NOT NULL DEFAULT '[]'::jsonb,
  allowed_models jsonb NOT NULL DEFAULT '[]'::jsonb,
  max_active_leases integer NOT NULL CHECK (max_active_leases > 0),
  per_session_max_leases integer NOT NULL DEFAULT 1 CHECK (per_session_max_leases > 0),
  lease_ttl_seconds integer NOT NULL DEFAULT 900 CHECK (lease_ttl_seconds > 0),
  lease_max_seconds integer NOT NULL DEFAULT 3600 CHECK (lease_max_seconds >= lease_ttl_seconds),
  default_max_failures integer NOT NULL DEFAULT 3 CHECK (default_max_failures > 0),
  max_releases_per_task integer NOT NULL DEFAULT 3 CHECK (max_releases_per_task >= 0),
  default_verification jsonb NOT NULL DEFAULT '{"mode":"evidence","required_evidence":["tests"]}'::jsonb,
  budget jsonb NOT NULL DEFAULT '{"currency":"USD","monthly_limit_usd":null}'::jsonb,
  sla jsonb NOT NULL DEFAULT '{"target_wait_seconds":600,"aging_boost_per_minute":0.05}'::jsonb,
  fairness_group text,
  quota_weight numeric NOT NULL DEFAULT 1.0,
  revision integer NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id)
);

CREATE TABLE artifacts (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  ref text NOT NULL,
  kind text NOT NULL DEFAULT 'file',
  current_version text NOT NULL,
  size_tokens integer NOT NULL CHECK (size_tokens >= 0),
  acl jsonb NOT NULL DEFAULT '[]'::jsonb,
  trust text NOT NULL DEFAULT 'source_code',
  metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
  revision integer NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, ref)
);

CREATE TABLE artifact_versions (
  artifact_id text NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
  version text NOT NULL,
  size_tokens integer NOT NULL CHECK (size_tokens >= 0),
  content text,
  content_uri text,
  content_type text,
  trust text NOT NULL DEFAULT 'source_code',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (artifact_id, version)
);

CREATE TABLE tasks (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  pool_id text NOT NULL REFERENCES pools(id),
  title text NOT NULL,
  goal text NOT NULL,
  constraints jsonb NOT NULL DEFAULT '[]'::jsonb,
  acceptance_criteria jsonb NOT NULL DEFAULT '[]'::jsonb,
  status text NOT NULL CHECK (status IN ('blocked', 'ready', 'leased', 'verification_pending', 'done', 'failed', 'cancelled')),
  priority integer NOT NULL DEFAULT 50 CHECK (priority BETWEEN 0 AND 100),
  value numeric NOT NULL DEFAULT 1.0 CHECK (value >= 0),
  deadline_at timestamptz,
  capabilities jsonb NOT NULL DEFAULT '[]'::jsonb,
  context_needs jsonb NOT NULL DEFAULT '[]'::jsonb,
  write_scope jsonb NOT NULL DEFAULT '[]'::jsonb,
  verification jsonb NOT NULL,
  max_failures integer NOT NULL CHECK (max_failures > 0),
  attempts_started integer NOT NULL DEFAULT 0,
  failures integer NOT NULL DEFAULT 0,
  releases integer NOT NULL DEFAULT 0,
  fencing_seq integer NOT NULL DEFAULT 0,
  avoid_session_id text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz,
  failed_at timestamptz,
  cancelled_at timestamptz,
  revision integer NOT NULL DEFAULT 1,
  UNIQUE (workspace_id, id)
);

CREATE INDEX tasks_ready_pool_idx ON tasks (workspace_id, pool_id, status, priority DESC, created_at);
CREATE INDEX tasks_workspace_status_idx ON tasks (workspace_id, status);
CREATE INDEX tasks_context_needs_gin ON tasks USING gin (context_needs);

CREATE TABLE task_dependencies (
  task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  depends_on_task_id text NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  PRIMARY KEY (task_id, depends_on_task_id),
  CHECK (task_id <> depends_on_task_id)
);

CREATE INDEX task_dependencies_dep_idx ON task_dependencies (depends_on_task_id);

CREATE TABLE sessions (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  agent jsonb NOT NULL,
  pool_ids jsonb NOT NULL DEFAULT '[]'::jsonb,
  acl_subjects jsonb NOT NULL DEFAULT '[]'::jsonb,
  context_window_tokens integer NOT NULL CHECK (context_window_tokens > 0),
  reserved_output_tokens integer NOT NULL DEFAULT 0 CHECK (reserved_output_tokens >= 0),
  telemetry_mode text NOT NULL DEFAULT 'snapshot',
  frame jsonb,
  budget_limit_usd numeric,
  budget_hard_limit boolean NOT NULL DEFAULT true,
  status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retiring', 'closed')),
  manifest_revision integer NOT NULL DEFAULT 0,
  manifest_source text NOT NULL DEFAULT 'snapshot',
  manifest_used_tokens integer NOT NULL DEFAULT 0,
  manifest_observed_at timestamptz,
  token_hash text NOT NULL UNIQUE,
  revision integer NOT NULL DEFAULT 1,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  closed_at timestamptz,
  UNIQUE (workspace_id, id)
);

CREATE TABLE session_manifest_entries (
  session_id text NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  artifact_id text NOT NULL REFERENCES artifacts(id),
  version text NOT NULL,
  state text NOT NULL CHECK (state IN ('in_context', 'seen', 'stale', 'unknown')),
  position text NOT NULL DEFAULT 'unknown',
  tokens integer NOT NULL DEFAULT 0 CHECK (tokens >= 0),
  cache_state text NOT NULL DEFAULT 'unknown',
  cache_confidence numeric NOT NULL DEFAULT 0 CHECK (cache_confidence >= 0 AND cache_confidence <= 1),
  last_turn integer,
  last_read_at timestamptz,
  PRIMARY KEY (session_id, artifact_id)
);

CREATE TABLE leases (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  task_id text NOT NULL REFERENCES tasks(id),
  session_id text NOT NULL REFERENCES sessions(id),
  attempt integer NOT NULL CHECK (attempt > 0),
  fencing_token integer NOT NULL CHECK (fencing_token > 0),
  status text NOT NULL CHECK (status IN ('active', 'submitted', 'completed', 'failed', 'released', 'expired', 'revoked')),
  acquired_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  max_expires_at timestamptz NOT NULL,
  pinned_artifacts jsonb NOT NULL DEFAULT '[]'::jsonb,
  wait_ms integer,
  close_reason text,
  closed_at timestamptz,
  UNIQUE (task_id, attempt),
  UNIQUE (task_id, fencing_token)
);

CREATE UNIQUE INDEX leases_one_open_per_task ON leases (task_id) WHERE status IN ('active', 'submitted');
CREATE INDEX leases_session_status_idx ON leases (session_id, status);
CREATE INDEX leases_active_expiry_idx ON leases (expires_at) WHERE status = 'active';
CREATE INDEX leases_task_idx ON leases (task_id);

CREATE TABLE resource_locks (
  lease_id text NOT NULL REFERENCES leases(id) ON DELETE CASCADE,
  lock_key text NOT NULL,
  task_id text NOT NULL REFERENCES tasks(id),
  session_id text NOT NULL REFERENCES sessions(id),
  PRIMARY KEY (lease_id, lock_key)
);

CREATE INDEX resource_locks_key_idx ON resource_locks (lock_key);
CREATE INDEX resource_locks_task_idx ON resource_locks (task_id);

CREATE TABLE verifications (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  task_id text NOT NULL REFERENCES tasks(id),
  lease_id text NOT NULL REFERENCES leases(id),
  mode text NOT NULL,
  status text NOT NULL CHECK (status IN ('pending', 'passed', 'failed')),
  evidence jsonb NOT NULL DEFAULT '{}'::jsonb,
  reviewer text,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX verifications_task_idx ON verifications (task_id, created_at DESC);

CREATE TABLE decisions (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  session_id text NOT NULL REFERENCES sessions(id),
  request_id text,
  result text NOT NULL,
  selected_task_id text,
  lease_id text,
  manifest_revision integer NOT NULL DEFAULT 0,
  policy text NOT NULL DEFAULT 'rules_v0',
  fallback boolean NOT NULL DEFAULT false,
  reason_codes jsonb NOT NULL DEFAULT '[]'::jsonb,
  candidates jsonb NOT NULL DEFAULT '[]'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX decisions_session_idx ON decisions (session_id, created_at DESC);

CREATE TABLE usage_records (
  id bigserial PRIMARY KEY,
  workspace_id text NOT NULL,
  session_id text NOT NULL REFERENCES sessions(id),
  lease_id text REFERENCES leases(id),
  task_id text REFERENCES tasks(id),
  provider text NOT NULL,
  model text NOT NULL,
  uncached_input_tokens bigint NOT NULL DEFAULT 0 CHECK (uncached_input_tokens >= 0),
  cache_read_input_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_read_input_tokens >= 0),
  cache_write_input_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_input_tokens >= 0),
  output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
  cost_usd numeric(14, 6) NOT NULL DEFAULT 0,
  source text NOT NULL DEFAULT 'tools',
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX usage_records_session_idx ON usage_records (session_id);
CREATE INDEX usage_records_task_idx ON usage_records (task_id);

CREATE TABLE idempotency_keys (
  workspace_id text NOT NULL,
  scope text NOT NULL,
  route text NOT NULL,
  idem_key text NOT NULL,
  request_hash text NOT NULL,
  status_code integer NOT NULL,
  response_body jsonb NOT NULL,
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, scope, route, idem_key)
);

CREATE INDEX idempotency_expiry_idx ON idempotency_keys (expires_at);
