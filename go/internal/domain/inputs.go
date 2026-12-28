package domain

import "encoding/json"

type ArtifactVersionInput struct {
	ArtifactID  string         `json:"artifact_id"`
	Ref         string         `json:"ref"`
	Kind        string         `json:"kind"`
	Version     string         `json:"version"`
	SizeTokens  int            `json:"size_tokens"`
	Content     *string        `json:"content"`
	ContentURI  *string        `json:"content_uri"`
	ContentType *string        `json:"content_type"`
	ACL         []string       `json:"acl"`
	Trust       string         `json:"trust"`
	Metadata    map[string]any `json:"metadata"`
}

type BudgetInput struct {
	Currency        string   `json:"currency"`
	MonthlyLimitUSD *float64 `json:"monthly_limit_usd"`
}

type SLAInput struct {
	TargetWaitSeconds   *int     `json:"target_wait_seconds"`
	AgingBoostPerMinute *float64 `json:"aging_boost_per_minute"`
}

type PoolCreateInput struct {
	Name                string              `json:"name"`
	Description         *string             `json:"description"`
	Enabled             *bool               `json:"enabled"`
	AllowedCapabilities []string            `json:"allowed_capabilities"`
	AllowedModels       []string            `json:"allowed_models"`
	MaxActiveLeases     *int                `json:"max_active_leases"`
	PerSessionMaxLeases *int                `json:"per_session_max_leases"`
	LeaseTTLSeconds     *int                `json:"lease_ttl_seconds"`
	LeaseMaxSeconds     *int                `json:"lease_max_seconds"`
	DefaultMaxFailures  *int                `json:"default_max_failures"`
	MaxReleasesPerTask  *int                `json:"max_releases_per_task"`
	DefaultVerification *VerificationPolicy `json:"default_verification"`
	Budget              *BudgetInput        `json:"budget"`
	SLA                 *SLAInput           `json:"sla"`
	FairnessGroup       *string             `json:"fairness_group"`
	QuotaWeight         *float64            `json:"quota_weight"`
}

type PoolPatchInput struct {
	Name                *string             `json:"name"`
	Description         *string             `json:"description"`
	Enabled             *bool               `json:"enabled"`
	AllowedCapabilities *[]string           `json:"allowed_capabilities"`
	AllowedModels       *[]string           `json:"allowed_models"`
	MaxActiveLeases     *int                `json:"max_active_leases"`
	PerSessionMaxLeases *int                `json:"per_session_max_leases"`
	LeaseTTLSeconds     *int                `json:"lease_ttl_seconds"`
	LeaseMaxSeconds     *int                `json:"lease_max_seconds"`
	DefaultMaxFailures  *int                `json:"default_max_failures"`
	MaxReleasesPerTask  *int                `json:"max_releases_per_task"`
	DefaultVerification *VerificationPolicy `json:"default_verification"`
	Budget              *BudgetInput        `json:"budget"`
	SLA                 *SLAInput           `json:"sla"`
	FairnessGroup       *string             `json:"fairness_group"`
	QuotaWeight         *float64            `json:"quota_weight"`
}

// HookEvent is one normalized harness/gateway telemetry event accepted by the
// hooks adapter (POST /v1/adapters/hooks/{sessionId}). Hook names are
// normalized leniently: PostToolUse, post_tool_use and post-tool-use are the
// same hook.
type HookEvent struct {
	Hook                string      `json:"hook"`
	Tool                string      `json:"tool,omitempty"`
	FilePath            string      `json:"file_path,omitempty"`
	ArtifactID          string      `json:"artifact_id,omitempty"`
	ArtifactRef         string      `json:"artifact_ref,omitempty"`
	Action              string      `json:"action,omitempty"` // seen|read|written|write|edit|evicted (optional override)
	Tokens              *int        `json:"tokens,omitempty"`
	CacheState          *string     `json:"cache_state,omitempty"`
	Position            *string     `json:"position,omitempty"`
	Usage               *UsageInput `json:"usage,omitempty"`
	LeaseID             *string     `json:"lease_id,omitempty"`
	RetainedArtifactIDs *[]string   `json:"retained_artifact_ids,omitempty"`
}

// HookBatchInput is the body of POST /v1/adapters/hooks/{sessionId}.
// RepoRoot + RepoRef translate tool file paths (for example
// /workspace/shop/foo.go) into artifact refs (repo://shop/foo.go).
type HookBatchInput struct {
	Source   string      `json:"source"` // hooks (default) | gateway | sdk | self_report
	RepoRef  string      `json:"repo_ref,omitempty"`
	RepoRoot string      `json:"repo_root,omitempty"`
	Events   []HookEvent `json:"events"`
}

// ExternalTaskInput is the normalized payload accepted by task adapters
// (HTTP push endpoint and HTTP pull pollers). Identity is (source, external_id).
type ExternalTaskInput struct {
	Source             string              `json:"source"`
	ExternalID         string              `json:"external_id"`
	ExternalURL        string              `json:"external_url"`
	PoolID             string              `json:"pool_id"`
	Title              string              `json:"title"`
	Goal               *string             `json:"goal"`
	Constraints        []string            `json:"constraints"`
	AcceptanceCriteria []string            `json:"acceptance_criteria"`
	Priority           *int                `json:"priority"`
	Value              *float64            `json:"value"`
	DeadlineAt         *string             `json:"deadline_at"`
	Capabilities       []string            `json:"capabilities"`
	ContextNeeds       []ContextNeed       `json:"context_needs"`
	Dependencies       []string            `json:"dependencies"`
	WriteScope         *[]string           `json:"write_scope"`
	Verification       *VerificationPolicy `json:"verification"`
	MaxFailures        *int                `json:"max_failures"`
	Metadata           map[string]any      `json:"metadata"`
	AutoProfile        *bool               `json:"auto_profile,omitempty"`
}

// ExternalTaskBatchInput is the body of the batch HTTP adapter endpoint.
type ExternalTaskBatchInput struct {
	Source string              `json:"source"`
	Tasks  []ExternalTaskInput `json:"tasks"`
}

type TaskCreateInput struct {
	PoolID             string              `json:"pool_id"`
	Title              string              `json:"title"`
	Goal               *string             `json:"goal"`
	Constraints        []string            `json:"constraints"`
	AcceptanceCriteria []string            `json:"acceptance_criteria"`
	Priority           *int                `json:"priority"`
	Value              *float64            `json:"value"`
	DeadlineAt         *string             `json:"deadline_at"`
	Capabilities       []string            `json:"capabilities"`
	ContextNeeds       []ContextNeed       `json:"context_needs"`
	Dependencies       []string            `json:"dependencies"`
	WriteScope         *[]string           `json:"write_scope"`
	Verification       *VerificationPolicy `json:"verification"`
	MaxFailures        *int                `json:"max_failures"`
	Metadata           map[string]any      `json:"metadata"`
	AutoProfile        *bool               `json:"auto_profile,omitempty"`
}

type TaskPatchInput struct {
	Title              *string             `json:"title"`
	Goal               *string             `json:"goal"`
	Constraints        *[]string           `json:"constraints"`
	AcceptanceCriteria *[]string           `json:"acceptance_criteria"`
	Priority           *int                `json:"priority"`
	Value              *float64            `json:"value"`
	DeadlineAt         json.RawMessage     `json:"deadline_at"`
	Capabilities       *[]string           `json:"capabilities"`
	ContextNeeds       *[]ContextNeed      `json:"context_needs"`
	Dependencies       *[]string           `json:"dependencies"`
	WriteScope         *[]string           `json:"write_scope"`
	Verification       *VerificationPolicy `json:"verification"`
	MaxFailures        *int                `json:"max_failures"`
}

type CancelInput struct {
	Reason string `json:"reason"`
}

type SessionBudgetInput struct {
	LimitUSD  *float64 `json:"limit_usd"`
	HardLimit *bool    `json:"hard_limit"`
}

type CacheInput struct {
	State      *string  `json:"state"`
	Confidence *float64 `json:"confidence"`
}

type ManifestEntryInput struct {
	ArtifactID string      `json:"artifact_id"`
	Version    string      `json:"version"`
	State      string      `json:"state"`
	Position   *string     `json:"position"`
	Tokens     int         `json:"tokens"`
	Cache      *CacheInput `json:"cache"`
	LastTurn   *int        `json:"last_turn"`
	LastReadAt *string     `json:"last_read_at"`
}

type InitialManifestInput struct {
	UsedTokens int                  `json:"used_tokens"`
	Entries    []ManifestEntryInput `json:"entries"`
}

type SessionCreateInput struct {
	Agent                SessionAgent          `json:"agent"`
	PoolIDs              []string              `json:"pool_ids"`
	ACLSubjects          []string              `json:"acl_subjects"`
	ContextWindowTokens  int                   `json:"context_window_tokens"`
	ReservedOutputTokens *int                  `json:"reserved_output_tokens"`
	TelemetryMode        *string               `json:"telemetry_mode"`
	Frame                json.RawMessage       `json:"frame"`
	Budget               *SessionBudgetInput   `json:"budget"`
	InitialManifest      *InitialManifestInput `json:"initial_manifest"`
	SchedulerPolicy      *string               `json:"scheduler_policy,omitempty"`
}

type SessionPatchInput struct {
	PoolIDs     *[]string           `json:"pool_ids"`
	ACLSubjects *[]string           `json:"acl_subjects"`
	Frame       json.RawMessage     `json:"frame"`
	Budget      *SessionBudgetInput `json:"budget"`
}

type SessionCloseInput struct {
	RevokeLeases *bool  `json:"revoke_leases"`
	Reason       string `json:"reason"`
}

type ManifestPutInput struct {
	BaseRevision int                  `json:"base_revision"`
	Source       *string              `json:"source"`
	UsedTokens   int                  `json:"used_tokens"`
	ObservedAt   *string              `json:"observed_at"`
	Entries      []ManifestEntryInput `json:"entries"`
}

type ArtifactSeenInput struct {
	ArtifactID string  `json:"artifact_id"`
	Version    string  `json:"version"`
	Tokens     *int    `json:"tokens"`
	Position   *string `json:"position"`
	CacheState *string `json:"cache_state"`
}

type UsageInput struct {
	Provider              string `json:"provider"`
	Model                 string `json:"model"`
	UncachedInputTokens   int    `json:"uncached_input_tokens"`
	CacheReadInputTokens  int    `json:"cache_read_input_tokens"`
	CacheWriteInputTokens int    `json:"cache_write_input_tokens"`
	OutputTokens          int    `json:"output_tokens"`
}

type ContextEventInput struct {
	Type                string              `json:"type"`
	At                  *string             `json:"at"`
	Artifacts           []ArtifactSeenInput `json:"artifacts"`
	ArtifactIDs         []string            `json:"artifact_ids"`
	LeaseID             *string             `json:"lease_id"`
	Usage               *UsageInput         `json:"usage"`
	RetainedArtifactIDs *[]string           `json:"retained_artifact_ids"`
}

type ContextEventsInput struct {
	Events []ContextEventInput `json:"events"`
}

type GetContextInput struct {
	ArtifactID   string `json:"artifact_id"`
	Ref          string `json:"ref"`
	Version      string `json:"version"`
	Mode         string `json:"mode"`
	SinceVersion string `json:"since_version"`
	MaxTokens    *int   `json:"max_tokens"`
	Focus        string `json:"focus"`
}

type ArtifactRefInput struct {
	ArtifactID string `json:"artifact_id"`
	Version    string `json:"version"`
	Tokens     *int   `json:"tokens"`
}

type CompactionInput struct {
	RetainedArtifactIDs *[]string `json:"retained_artifact_ids"`
}

type ReportUsageInput struct {
	LeaseID          *string            `json:"lease_id"`
	Usage            *UsageInput        `json:"usage"`
	ArtifactsRead    []ArtifactRefInput `json:"artifacts_read"`
	ArtifactsWritten []ArtifactRefInput `json:"artifacts_written"`
	Turns            *int               `json:"turns"`
	Compaction       *CompactionInput   `json:"compaction"`
	ContextReset     *bool              `json:"context_reset"`
	RequestID        string             `json:"request_id"`
}

type NextTaskInput struct {
	WaitSeconds *int     `json:"wait_seconds"`
	PoolIDs     []string `json:"pool_ids"`
	RequestID   string   `json:"request_id"`
}

type PeekNextInput struct {
	PoolIDs       []string `json:"pool_ids"`
	MaxCandidates *int     `json:"max_candidates"`
}

type HeartbeatInput struct {
	FencingToken  int    `json:"fencing_token"`
	ExtendSeconds *int   `json:"extend_seconds"`
	RequestID     string `json:"request_id"`
}

type VerificationCheck struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	EvidenceRef string `json:"evidence_ref"`
}

type CompleteVerificationInput struct {
	Checks []VerificationCheck `json:"checks"`
}

type ArtifactTouched struct {
	ArtifactID string `json:"artifact_id"`
	Ref        string `json:"ref"`
	ToVersion  string `json:"to_version"`
	Change     string `json:"change"`
}

type CompleteTaskInput struct {
	FencingToken     int                        `json:"fencing_token"`
	Summary          string                     `json:"summary"`
	Verification     *CompleteVerificationInput `json:"verification"`
	ArtifactsTouched []ArtifactTouched          `json:"artifacts_touched"`
	Usage            *UsageInput                `json:"usage"`
	RequestID        string                     `json:"request_id"`
}

type FailTaskInput struct {
	FencingToken   int      `json:"fencing_token"`
	FailureClass   string   `json:"failure_class"`
	Summary        string   `json:"summary"`
	EvidenceRefs   []string `json:"evidence_refs"`
	RetryRequested *bool    `json:"retry_requested"`
	RequestID      string   `json:"request_id"`
}

type ReleaseTaskInput struct {
	FencingToken int    `json:"fencing_token"`
	Reason       string `json:"reason"`
	Summary      string `json:"summary"`
	RequestID    string `json:"request_id"`
}

type VerificationInput struct {
	Status       string              `json:"status"`
	Summary      *string             `json:"summary"`
	EvidenceRefs []string            `json:"evidence_refs"`
	Checks       []VerificationCheck `json:"checks"`
	Reviewer     *string             `json:"reviewer"`
}

// MCP argument wrappers include lease_id in the schema/input.
type RenewLeaseArgs struct {
	LeaseID string `json:"lease_id"`
	HeartbeatInput
}

type CompleteTaskArgs struct {
	LeaseID string `json:"lease_id"`
	CompleteTaskInput
}

type FailTaskArgs struct {
	LeaseID string `json:"lease_id"`
	FailTaskInput
}

type ReleaseTaskArgs struct {
	LeaseID string `json:"lease_id"`
	ReleaseTaskInput
}

// CodeGraphBuildInput is the body of POST /v1/code-graph/build.
type CodeGraphBuildInput struct {
	Root       string `json:"root"`
	RepoRef    string `json:"repo_ref"`
	IncludeGit *bool  `json:"include_git,omitempty"`
	MaxCommits *int   `json:"max_commits,omitempty"`
}

// CodeEdgeInput is one manually/externally supplied graph edge. It is used by
// LSP/SCIP/tree-sitter importers and can also be written by admins.
type CodeEdgeInput struct {
	FromRef    string         `json:"from_ref"`
	ToRef      string         `json:"to_ref"`
	Kind       string         `json:"kind"`
	Weight     *float64       `json:"weight,omitempty"`
	Confidence *float64       `json:"confidence,omitempty"`
	Evidence   map[string]any `json:"evidence,omitempty"`
}

// CodeEdgeBatchInput is the body of POST /v1/code-graph/edges.
type CodeEdgeBatchInput struct {
	Edges []CodeEdgeInput `json:"edges"`
}

// TaskProfileInput is the body of POST /v1/tasks/{taskId}/profile.
type TaskProfileInput struct {
	Apply         bool     `json:"apply"`
	SeedRefs      []string `json:"seed_refs,omitempty"`
	MaxNeeds      *int     `json:"max_needs,omitempty"`
	MinConfidence *float64 `json:"min_confidence,omitempty"`
	MaxDepth      *int     `json:"max_depth,omitempty"`
}

// BatchPlanInput is the body of POST /v1/batch-planner/plan.
type BatchPlanInput struct {
	PoolIDs     []string `json:"pool_ids,omitempty"`
	SessionIDs  []string `json:"session_ids,omitempty"`
	MaxSessions *int     `json:"max_sessions,omitempty"`
	MaxTasks    *int     `json:"max_tasks,omitempty"`
}

// HandoffInput is the body of POST /v1/sessions/{sessionId}/handoff.
// Defaults: retire_source=true, create_session=true, carry_manifest=false.
type HandoffInput struct {
	Reason               string   `json:"reason"`
	Notes                string   `json:"notes,omitempty"`
	EvidenceRefs         []string `json:"evidence_refs,omitempty"`
	RetireSource         *bool    `json:"retire_source,omitempty"`
	RevokeLeases         bool     `json:"revoke_leases,omitempty"`
	CreateSession        *bool    `json:"create_session,omitempty"`
	CarryManifest        bool     `json:"carry_manifest,omitempty"`
	ContextWindowTokens  *int     `json:"context_window_tokens,omitempty"`
	ReservedOutputTokens *int     `json:"reserved_output_tokens,omitempty"`
}
