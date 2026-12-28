package domain

// RetentionInput is the body of POST /v1/maintenance/retention. Each threshold
// is optional (nil/0 skips that table); days must be 1..3650.
type RetentionInput struct {
	DecisionsOlderThanDays  *int  `json:"decisions_older_than_days,omitempty"`
	UsageOlderThanDays      *int  `json:"usage_older_than_days,omitempty"`
	AuditOlderThanDays      *int  `json:"audit_older_than_days,omitempty"`
	PurgeExpiredIdempotency *bool `json:"purge_expired_idempotency_keys,omitempty"`
	DryRun                  bool  `json:"dry_run,omitempty"`
}
