-- Automatic A/B experiment assignment records how scheduler_policy was chosen:
-- explicit admin choice, auto treatment/control bucket, or guardrail fallback.

ALTER TABLE sessions ADD COLUMN assignment_source text NOT NULL DEFAULT 'explicit'
  CHECK (assignment_source IN ('explicit', 'auto_treatment', 'auto_control', 'auto_guardrail'));
