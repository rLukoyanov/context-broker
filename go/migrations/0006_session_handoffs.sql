-- Session handoff packages and graceful retirement.
-- Handoff records the compact state passed from a retiring session to a fresh
-- replacement session: frame, manifest artifact versions, recent completed
-- tasks, budget, explicit evidence refs/notes.
-- A replacement session created by handoff records assignment_source='handoff'.

ALTER TABLE sessions DROP CONSTRAINT IF EXISTS sessions_assignment_source_check;
ALTER TABLE sessions ADD CONSTRAINT sessions_assignment_source_check
  CHECK (assignment_source IN ('explicit', 'auto_treatment', 'auto_control', 'auto_guardrail', 'handoff'));

CREATE TABLE session_handoffs (
  id text PRIMARY KEY,
  workspace_id text NOT NULL,
  from_session_id text NOT NULL REFERENCES sessions(id),
  to_session_id text REFERENCES sessions(id),
  reason text NOT NULL DEFAULT '',
  package jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX session_handoffs_from_idx ON session_handoffs (workspace_id, from_session_id, created_at DESC);
CREATE INDEX session_handoffs_to_idx ON session_handoffs (workspace_id, to_session_id);
