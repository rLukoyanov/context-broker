package domain

import (
	"encoding/json"
	"time"
)

const (
	StatusBlocked             = "blocked"
	StatusReady               = "ready"
	StatusLeased              = "leased"
	StatusVerificationPending = "verification_pending"
	StatusDone                = "done"
	StatusFailed              = "failed"
	StatusCancelled           = "cancelled"
)

type VerificationPolicy struct {
	Mode             string   `json:"mode"`
	RequiredEvidence []string `json:"required_evidence"`
}

type Budget struct {
	Currency        string   `json:"currency"`
	MonthlyLimitUSD *float64 `json:"monthly_limit_usd"`
}

type SLA struct {
	TargetWaitSeconds   int     `json:"target_wait_seconds"`
	AgingBoostPerMinute float64 `json:"aging_boost_per_minute"`
}

type ContextNeed struct {
	ArtifactID string  `json:"artifact_id,omitempty"`
	Ref        string  `json:"ref,omitempty"`
	Version    string  `json:"version,omitempty"`
	Necessity  string  `json:"necessity"`
	Operation  string  `json:"operation"`
	Weight     float64 `json:"weight,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	Reason     string  `json:"reason,omitempty"`
}

type PoolRow struct {
	ID                  string
	WorkspaceID         string
	Name                string
	Description         string
	Enabled             bool
	AllowedCapabilities []string
	AllowedModels       []string
	MaxActiveLeases     int
	PerSessionMaxLeases int
	LeaseTTLSeconds     int
	LeaseMaxSeconds     int
	DefaultMaxFailures  int
	MaxReleasesPerTask  int
	DefaultVerification VerificationPolicy
	Budget              Budget
	SLA                 SLA
	FairnessGroup       *string
	QuotaWeight         float64
	Revision            int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type PoolView struct {
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	Description         string             `json:"description"`
	Enabled             bool               `json:"enabled"`
	AllowedCapabilities []string           `json:"allowed_capabilities"`
	AllowedModels       []string           `json:"allowed_models"`
	MaxActiveLeases     int                `json:"max_active_leases"`
	PerSessionMaxLeases int                `json:"per_session_max_leases"`
	LeaseTTLSeconds     int                `json:"lease_ttl_seconds"`
	LeaseMaxSeconds     int                `json:"lease_max_seconds"`
	DefaultMaxFailures  int                `json:"default_max_failures"`
	MaxReleasesPerTask  int                `json:"max_releases_per_task"`
	DefaultVerification VerificationPolicy `json:"default_verification"`
	Budget              Budget             `json:"budget"`
	SLA                 SLA                `json:"sla"`
	FairnessGroup       *string            `json:"fairness_group"`
	QuotaWeight         float64            `json:"quota_weight"`
	Revision            int                `json:"revision"`
	CreatedAt           time.Time          `json:"created_at"`
	UpdatedAt           time.Time          `json:"updated_at"`
}

type TaskRow struct {
	ID                 string
	WorkspaceID        string
	PoolID             string
	Title              string
	Goal               string
	Constraints        []string
	AcceptanceCriteria []string
	Status             string
	Priority           int
	Value              float64
	DeadlineAt         *time.Time
	Capabilities       []string
	ContextNeeds       []ContextNeed
	WriteScope         []string
	Verification       VerificationPolicy
	MaxFailures        int
	AttemptsStarted    int
	Failures           int
	Releases           int
	FencingSeq         int
	AvoidSessionID     *string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	CompletedAt        *time.Time
	FailedAt           *time.Time
	CancelledAt        *time.Time
	Revision           int
	// Origin: "api" for tasks created via the regular control plane, or the
	// adapter/source name for externally supplied tasks.
	Source           string
	ExternalID       *string
	ExternalURL      *string
	ExternalMetadata json.RawMessage
	// Derived fields.
	Dependencies []string
	BlockedBy    []string
}

type TaskView struct {
	ID                 string             `json:"id"`
	PoolID             string             `json:"pool_id"`
	Title              string             `json:"title"`
	Goal               string             `json:"goal"`
	Constraints        []string           `json:"constraints"`
	AcceptanceCriteria []string           `json:"acceptance_criteria"`
	Status             string             `json:"status"`
	Priority           int                `json:"priority"`
	Value              float64            `json:"value"`
	DeadlineAt         *time.Time         `json:"deadline_at"`
	Capabilities       []string           `json:"capabilities"`
	ContextNeeds       []ContextNeed      `json:"context_needs"`
	Dependencies       []string           `json:"dependencies"`
	WriteScope         []string           `json:"write_scope"`
	Verification       VerificationPolicy `json:"verification"`
	MaxFailures        int                `json:"max_failures"`
	AttemptsStarted    int                `json:"attempts_started"`
	Failures           int                `json:"failures"`
	Releases           int                `json:"releases"`
	BlockedBy          []string           `json:"blocked_by"`
	Revision           int                `json:"revision"`
	CreatedAt          time.Time          `json:"created_at"`
	UpdatedAt          time.Time          `json:"updated_at"`
	Source             string             `json:"source"`
	ExternalID         *string            `json:"external_id,omitempty"`
	ExternalURL        *string            `json:"external_url,omitempty"`
	ExternalMetadata   json.RawMessage    `json:"external_metadata,omitempty"`
}

type ArtifactRow struct {
	ID             string
	WorkspaceID    string
	Ref            string
	Kind           string
	CurrentVersion string
	SizeTokens     int
	ACL            []string
	Trust          string
	Metadata       json.RawMessage
	Revision       int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type ArtifactView struct {
	ID             string          `json:"id"`
	Ref            string          `json:"ref"`
	Kind           string          `json:"kind"`
	CurrentVersion string          `json:"current_version"`
	SizeTokens     int             `json:"size_tokens"`
	ACL            []string        `json:"acl"`
	Trust          string          `json:"trust"`
	Metadata       json.RawMessage `json:"metadata"`
	Revision       int             `json:"revision"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type ArtifactVersionRow struct {
	ArtifactID  string
	Version     string
	SizeTokens  int
	Content     *string
	ContentURI  *string
	ContentType *string
	Trust       string
	CreatedAt   time.Time
}

type VersionRecordView struct {
	ArtifactID  string    `json:"artifact_id"`
	Version     string    `json:"version"`
	SizeTokens  int       `json:"size_tokens"`
	Content     *string   `json:"content"`
	ContentURI  *string   `json:"content_uri"`
	ContentType *string   `json:"content_type"`
	Trust       string    `json:"trust"`
	CreatedAt   time.Time `json:"created_at"`
}

type VersionMetaView struct {
	ArtifactID  string    `json:"artifact_id"`
	Version     string    `json:"version"`
	SizeTokens  int       `json:"size_tokens"`
	ContentType *string   `json:"content_type"`
	Trust       string    `json:"trust"`
	CreatedAt   time.Time `json:"created_at"`
}

type SessionAgent struct {
	Key          string   `json:"key"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	AccountScope string   `json:"account_scope,omitempty"`
}

type SessionRow struct {
	ID                   string
	WorkspaceID          string
	Agent                SessionAgent
	PoolIDs              []string
	ACLSubjects          []string
	ContextWindowTokens  int
	ReservedOutputTokens int
	TelemetryMode        string
	Frame                json.RawMessage
	BudgetLimitUSD       *float64
	BudgetHardLimit      bool
	Status               string
	ManifestRevision     int
	ManifestSource       string
	ManifestUsedTokens   int
	ManifestObservedAt   *time.Time
	SchedulerPolicy      string
	AssignmentSource     string
	TokenHash            string
	Revision             int
	CreatedAt            time.Time
	UpdatedAt            time.Time
	ClosedAt             *time.Time
}

type BudgetStatus struct {
	LimitUSD  *float64 `json:"limit_usd"`
	SpentUSD  float64  `json:"spent_usd"`
	HardLimit bool     `json:"hard_limit"`
}

type SessionView struct {
	ID                   string          `json:"id"`
	WorkspaceID          string          `json:"workspace_id"`
	Agent                SessionAgent    `json:"agent"`
	PoolIDs              []string        `json:"pool_ids"`
	ACLSubjects          []string        `json:"acl_subjects"`
	ContextWindowTokens  int             `json:"context_window_tokens"`
	ReservedOutputTokens int             `json:"reserved_output_tokens"`
	TelemetryMode        string          `json:"telemetry_mode"`
	Frame                json.RawMessage `json:"frame"`
	Budget               BudgetStatus    `json:"budget"`
	Status               string          `json:"status"`
	ActiveLeaseIDs       []string        `json:"active_lease_ids"`
	ManifestRevision     int             `json:"manifest_revision"`
	SchedulerPolicy      string          `json:"scheduler_policy"`
	AssignmentSource     string          `json:"assignment_source"`
	Revision             int             `json:"revision"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	ClosedAt             *time.Time      `json:"closed_at"`
}

type ManifestEntryRow struct {
	SessionID       string
	ArtifactID      string
	Version         string
	State           string
	Position        string
	Tokens          int
	CacheState      string
	CacheConfidence float64
	LastTurn        *int
	LastReadAt      *time.Time
}

type CacheView struct {
	State      string  `json:"state"`
	Confidence float64 `json:"confidence"`
}

type ManifestEntryView struct {
	ArtifactID string     `json:"artifact_id"`
	Version    string     `json:"version"`
	State      string     `json:"state"`
	Position   string     `json:"position"`
	Tokens     int        `json:"tokens"`
	Cache      CacheView  `json:"cache"`
	LastTurn   *int       `json:"last_turn,omitempty"`
	LastReadAt *time.Time `json:"last_read_at,omitempty"`
}

type ManifestView struct {
	SessionID  string              `json:"session_id"`
	Revision   int                 `json:"revision"`
	Source     string              `json:"source"`
	UsedTokens int                 `json:"used_tokens"`
	ObservedAt *time.Time          `json:"observed_at"`
	Entries    []ManifestEntryView `json:"entries"`
}

type PinnedArtifact struct {
	ArtifactID string `json:"artifact_id"`
	Version    string `json:"version"`
}

type LeaseRow struct {
	ID              string
	WorkspaceID     string
	TaskID          string
	SessionID       string
	Attempt         int
	FencingToken    int
	Status          string
	AcquiredAt      time.Time
	ExpiresAt       time.Time
	MaxExpiresAt    time.Time
	PinnedArtifacts []PinnedArtifact
	WaitMS          *int
	CloseReason     *string
	ClosedAt        *time.Time
}

type LeaseView struct {
	ID              string           `json:"id"`
	TaskID          string           `json:"task_id"`
	SessionID       string           `json:"session_id"`
	Attempt         int              `json:"attempt"`
	FencingToken    int              `json:"fencing_token"`
	Status          string           `json:"status"`
	AcquiredAt      time.Time        `json:"acquired_at"`
	ExpiresAt       time.Time        `json:"expires_at"`
	MaxExpiresAt    time.Time        `json:"max_expires_at"`
	PinnedArtifacts []PinnedArtifact `json:"pinned_artifacts"`
}

type DecisionRow struct {
	ID               string
	WorkspaceID      string
	SessionID        string
	RequestID        *string
	Result           string
	SelectedTaskID   *string
	LeaseID          *string
	ManifestRevision int
	Policy           string
	PolicyMode       string
	Fallback         bool
	ReasonCodes      []string
	Candidates       json.RawMessage
	Recommendation   json.RawMessage
	CreatedAt        time.Time
}

type DecisionView struct {
	ID               string          `json:"id"`
	SessionID        string          `json:"session_id"`
	Result           string          `json:"result"`
	SelectedTaskID   *string         `json:"selected_task_id"`
	LeaseID          *string         `json:"lease_id"`
	ManifestRevision int             `json:"manifest_revision"`
	Policy           string          `json:"policy"`
	PolicyMode       string          `json:"policy_mode"`
	Fallback         bool            `json:"fallback"`
	ReasonCodes      []string        `json:"reason_codes"`
	CreatedAt        time.Time       `json:"created_at"`
	Candidates       json.RawMessage `json:"candidates"`
	Recommendation   json.RawMessage `json:"recommendation,omitempty"`
}

func (p PoolRow) View() PoolView {
	return PoolView{
		ID: p.ID, Name: p.Name, Description: p.Description, Enabled: p.Enabled,
		AllowedCapabilities: nonNil(p.AllowedCapabilities), AllowedModels: nonNil(p.AllowedModels),
		MaxActiveLeases: p.MaxActiveLeases, PerSessionMaxLeases: p.PerSessionMaxLeases,
		LeaseTTLSeconds: p.LeaseTTLSeconds, LeaseMaxSeconds: p.LeaseMaxSeconds,
		DefaultMaxFailures: p.DefaultMaxFailures, MaxReleasesPerTask: p.MaxReleasesPerTask,
		DefaultVerification: p.DefaultVerification, Budget: p.Budget, SLA: p.SLA,
		FairnessGroup: p.FairnessGroup, QuotaWeight: p.QuotaWeight, Revision: p.Revision,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

func (t TaskRow) View() TaskView {
	source := t.Source
	if source == "" {
		source = "api"
	}
	var externalMeta json.RawMessage
	if len(t.ExternalMetadata) > 0 && string(t.ExternalMetadata) != "{}" && string(t.ExternalMetadata) != "null" {
		externalMeta = t.ExternalMetadata
	}
	return TaskView{
		ID: t.ID, PoolID: t.PoolID, Title: t.Title, Goal: t.Goal,
		Constraints: nonNil(t.Constraints), AcceptanceCriteria: nonNil(t.AcceptanceCriteria),
		Status: t.Status, Priority: t.Priority, Value: t.Value, DeadlineAt: t.DeadlineAt,
		Capabilities: nonNil(t.Capabilities), ContextNeeds: nonNilNeeds(t.ContextNeeds),
		Dependencies: nonNil(t.Dependencies), WriteScope: nonNil(t.WriteScope),
		Verification: t.Verification, MaxFailures: t.MaxFailures, AttemptsStarted: t.AttemptsStarted,
		Failures: t.Failures, Releases: t.Releases, BlockedBy: nonNil(t.BlockedBy),
		Revision: t.Revision, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Source: source, ExternalID: t.ExternalID, ExternalURL: t.ExternalURL, ExternalMetadata: externalMeta,
	}
}

func (a ArtifactRow) View() ArtifactView {
	meta := a.Metadata
	if len(meta) == 0 {
		meta = json.RawMessage(`{}`)
	}
	return ArtifactView{
		ID: a.ID, Ref: a.Ref, Kind: a.Kind, CurrentVersion: a.CurrentVersion,
		SizeTokens: a.SizeTokens, ACL: nonNil(a.ACL), Trust: a.Trust, Metadata: meta,
		Revision: a.Revision, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}
}

func (v ArtifactVersionRow) RecordView() VersionRecordView {
	return VersionRecordView{
		ArtifactID: v.ArtifactID, Version: v.Version, SizeTokens: v.SizeTokens,
		Content: v.Content, ContentURI: v.ContentURI, ContentType: v.ContentType,
		Trust: v.Trust, CreatedAt: v.CreatedAt,
	}
}

func (v ArtifactVersionRow) MetaView() VersionMetaView {
	return VersionMetaView{
		ArtifactID: v.ArtifactID, Version: v.Version, SizeTokens: v.SizeTokens,
		ContentType: v.ContentType, Trust: v.Trust, CreatedAt: v.CreatedAt,
	}
}

func (s SessionRow) View(spent float64, activeLeaseIDs []string) SessionView {
	frame := s.Frame
	if len(frame) == 0 {
		frame = json.RawMessage("null")
	}
	policy := s.SchedulerPolicy
	if policy == "" {
		policy = "context"
	}
	assignmentSource := s.AssignmentSource
	if assignmentSource == "" {
		assignmentSource = "explicit"
	}
	return SessionView{
		ID: s.ID, WorkspaceID: s.WorkspaceID, Agent: s.Agent,
		PoolIDs: nonNil(s.PoolIDs), ACLSubjects: nonNil(s.ACLSubjects),
		ContextWindowTokens: s.ContextWindowTokens, ReservedOutputTokens: s.ReservedOutputTokens,
		TelemetryMode: s.TelemetryMode, Frame: frame,
		Budget: BudgetStatus{LimitUSD: s.BudgetLimitUSD, SpentUSD: round6(spent), HardLimit: s.BudgetHardLimit},
		Status: s.Status, ActiveLeaseIDs: nonNil(activeLeaseIDs), ManifestRevision: s.ManifestRevision,
		SchedulerPolicy: policy, AssignmentSource: assignmentSource,
		Revision: s.Revision, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, ClosedAt: s.ClosedAt,
	}
}

func (m ManifestEntryRow) View() ManifestEntryView {
	return ManifestEntryView{
		ArtifactID: m.ArtifactID, Version: m.Version, State: m.State, Position: m.Position,
		Tokens: m.Tokens, Cache: CacheView{State: m.CacheState, Confidence: m.CacheConfidence},
		LastTurn: m.LastTurn, LastReadAt: m.LastReadAt,
	}
}

func (l LeaseRow) View() LeaseView {
	return LeaseView{
		ID: l.ID, TaskID: l.TaskID, SessionID: l.SessionID, Attempt: l.Attempt,
		FencingToken: l.FencingToken, Status: l.Status, AcquiredAt: l.AcquiredAt,
		ExpiresAt: l.ExpiresAt, MaxExpiresAt: l.MaxExpiresAt,
		PinnedArtifacts: nonNilPinned(l.PinnedArtifacts),
	}
}

func (d DecisionRow) View() DecisionView {
	cands := d.Candidates
	if len(cands) == 0 {
		cands = json.RawMessage(`[]`)
	}
	mode := d.PolicyMode
	if mode == "" {
		mode = "context"
	}
	var rec json.RawMessage
	if len(d.Recommendation) > 0 && string(d.Recommendation) != "null" {
		rec = d.Recommendation
	}
	return DecisionView{
		ID: d.ID, SessionID: d.SessionID, Result: d.Result, SelectedTaskID: d.SelectedTaskID,
		LeaseID: d.LeaseID, ManifestRevision: d.ManifestRevision, Policy: d.Policy, PolicyMode: mode,
		Fallback: d.Fallback, ReasonCodes: nonNil(d.ReasonCodes), CreatedAt: d.CreatedAt,
		Candidates: cands, Recommendation: rec,
	}
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilNeeds(v []ContextNeed) []ContextNeed {
	if v == nil {
		return []ContextNeed{}
	}
	return v
}

func nonNilPinned(v []PinnedArtifact) []PinnedArtifact {
	if v == nil {
		return []PinnedArtifact{}
	}
	return v
}

func round6(v float64) float64 {
	return float64(int64(v*1e6+0.5)) / 1e6
}
