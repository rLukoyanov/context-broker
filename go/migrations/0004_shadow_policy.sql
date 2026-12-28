-- Shadow / baseline scheduler policies for experiments (FR-57/FR-58).
-- scheduler_policy is fixed on the session at creation time:
--   context  - normal context-aware scheduler (default)
--   baseline - priority/FIFO fallback policy only (control group)
--   shadow   - issue tasks by baseline policy, but log what the context-aware
--              scheduler would have recommended in decisions.recommendation

ALTER TABLE sessions ADD COLUMN scheduler_policy text NOT NULL DEFAULT 'context'
  CHECK (scheduler_policy IN ('context', 'baseline', 'shadow'));

ALTER TABLE decisions ADD COLUMN policy_mode text NOT NULL DEFAULT 'context';
ALTER TABLE decisions ADD COLUMN recommendation jsonb;
