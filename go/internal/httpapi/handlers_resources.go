package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/context-broker/context-broker/internal/domain"
	"github.com/context-broker/context-broker/internal/service"
)

func ptrIntInRange(p *int, min, max int) bool {
	return p == nil || (*p >= min && *p <= max)
}

func ptrFloatInRange(p *float64, min, max float64) bool {
	return p == nil || (*p >= min && *p <= max)
}

func validateNonEmptyStrings(items []string, maxItems int, maxLen int, path string, issues *[]validationIssue) {
	if len(items) > maxItems {
		*issues = append(*issues, issue(path, "too many items"))
	}
	for i, item := range items {
		if item == "" {
			*issues = append(*issues, issue(path+"["+itoa(i)+"]", "must not be empty"))
		}
		if maxLen > 0 && len([]rune(item)) > maxLen {
			*issues = append(*issues, issue(path+"["+itoa(i)+"]", "value is too long"))
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func validatePoolCreate(in domain.PoolCreateInput, issues *[]validationIssue) {
	if !validLen(in.Name, 1, 200) {
		*issues = append(*issues, issue("name", "name must be 1..200 chars"))
	}
	if in.Description != nil && len([]rune(*in.Description)) > 2000 {
		*issues = append(*issues, issue("description", "description is too long"))
	}
	validateNonEmptyStrings(in.AllowedCapabilities, 50, 0, "allowed_capabilities", issues)
	validateNonEmptyStrings(in.AllowedModels, 50, 0, "allowed_models", issues)
	if !ptrIntInRange(in.MaxActiveLeases, 1, 1000) {
		*issues = append(*issues, issue("max_active_leases", "must be between 1 and 1000"))
	}
	if !ptrIntInRange(in.PerSessionMaxLeases, 1, 100) {
		*issues = append(*issues, issue("per_session_max_leases", "must be between 1 and 100"))
	}
	if !ptrIntInRange(in.LeaseTTLSeconds, 1, 86400) {
		*issues = append(*issues, issue("lease_ttl_seconds", "must be between 1 and 86400"))
	}
	if !ptrIntInRange(in.LeaseMaxSeconds, 1, 604800) {
		*issues = append(*issues, issue("lease_max_seconds", "must be between 1 and 604800"))
	}
	if !ptrIntInRange(in.DefaultMaxFailures, 1, 20) {
		*issues = append(*issues, issue("default_max_failures", "must be between 1 and 20"))
	}
	if !ptrIntInRange(in.MaxReleasesPerTask, 0, 20) {
		*issues = append(*issues, issue("max_releases_per_task", "must be between 0 and 20"))
	}
	if in.DefaultVerification != nil {
		if in.DefaultVerification.Mode == "" {
			*issues = append(*issues, issue("default_verification.mode", "mode is required"))
		}
		validateVerificationPolicy(*in.DefaultVerification, "default_verification", issues)
	}
	if in.Budget != nil {
		if in.Budget.MonthlyLimitUSD != nil && *in.Budget.MonthlyLimitUSD < 0 {
			*issues = append(*issues, issue("budget.monthly_limit_usd", "must be >= 0"))
		}
	}
	if in.SLA != nil {
		if in.SLA.TargetWaitSeconds != nil && *in.SLA.TargetWaitSeconds < 1 {
			*issues = append(*issues, issue("sla.target_wait_seconds", "must be >= 1"))
		}
		if in.SLA.AgingBoostPerMinute != nil && *in.SLA.AgingBoostPerMinute < 0 {
			*issues = append(*issues, issue("sla.aging_boost_per_minute", "must be >= 0"))
		}
	}
	if in.FairnessGroup != nil && *in.FairnessGroup == "" {
		*issues = append(*issues, issue("fairness_group", "must not be empty"))
	}
	if in.QuotaWeight != nil && *in.QuotaWeight < 0 {
		*issues = append(*issues, issue("quota_weight", "must be >= 0"))
	}
}

func validatePoolPatch(in domain.PoolPatchInput, issues *[]validationIssue) {
	if in.Name != nil && !validLen(*in.Name, 1, 200) {
		*issues = append(*issues, issue("name", "name must be 1..200 chars"))
	}
	if in.Description != nil && len([]rune(*in.Description)) > 2000 {
		*issues = append(*issues, issue("description", "description is too long"))
	}
	if in.AllowedCapabilities != nil {
		validateNonEmptyStrings(*in.AllowedCapabilities, 50, 0, "allowed_capabilities", issues)
	}
	if in.AllowedModels != nil {
		validateNonEmptyStrings(*in.AllowedModels, 50, 0, "allowed_models", issues)
	}
	if !ptrIntInRange(in.MaxActiveLeases, 1, 1000) {
		*issues = append(*issues, issue("max_active_leases", "must be between 1 and 1000"))
	}
	if !ptrIntInRange(in.PerSessionMaxLeases, 1, 100) {
		*issues = append(*issues, issue("per_session_max_leases", "must be between 1 and 100"))
	}
	if !ptrIntInRange(in.LeaseTTLSeconds, 1, 86400) {
		*issues = append(*issues, issue("lease_ttl_seconds", "must be between 1 and 86400"))
	}
	if !ptrIntInRange(in.LeaseMaxSeconds, 1, 604800) {
		*issues = append(*issues, issue("lease_max_seconds", "must be between 1 and 604800"))
	}
	if !ptrIntInRange(in.DefaultMaxFailures, 1, 20) {
		*issues = append(*issues, issue("default_max_failures", "must be between 1 and 20"))
	}
	if !ptrIntInRange(in.MaxReleasesPerTask, 0, 20) {
		*issues = append(*issues, issue("max_releases_per_task", "must be between 0 and 20"))
	}
	if in.DefaultVerification != nil {
		if in.DefaultVerification.Mode == "" {
			*issues = append(*issues, issue("default_verification.mode", "mode is required"))
		}
		validateVerificationPolicy(*in.DefaultVerification, "default_verification", issues)
	}
	if in.Budget != nil && in.Budget.MonthlyLimitUSD != nil && *in.Budget.MonthlyLimitUSD < 0 {
		*issues = append(*issues, issue("budget.monthly_limit_usd", "must be >= 0"))
	}
	if in.SLA != nil {
		if in.SLA.TargetWaitSeconds != nil && *in.SLA.TargetWaitSeconds < 1 {
			*issues = append(*issues, issue("sla.target_wait_seconds", "must be >= 1"))
		}
		if in.SLA.AgingBoostPerMinute != nil && *in.SLA.AgingBoostPerMinute < 0 {
			*issues = append(*issues, issue("sla.aging_boost_per_minute", "must be >= 0"))
		}
	}
	if in.FairnessGroup != nil && *in.FairnessGroup == "" {
		*issues = append(*issues, issue("fairness_group", "must not be empty"))
	}
	if in.QuotaWeight != nil && *in.QuotaWeight < 0 {
		*issues = append(*issues, issue("quota_weight", "must be >= 0"))
	}
}

func validateVerificationStrict(v domain.VerificationPolicy, path string, issues *[]validationIssue) {
	if v.Mode == "" {
		*issues = append(*issues, issue(path+".mode", "mode is required"))
	}
	validateVerificationPolicy(v, path, issues)
}

func validateTaskCreate(in domain.TaskCreateInput, issues *[]validationIssue) {
	if !validLen(in.PoolID, 1, 1000) {
		*issues = append(*issues, issue("pool_id", "pool_id is required"))
	}
	if !validLen(in.Title, 1, 500) {
		*issues = append(*issues, issue("title", "title must be 1..500 chars"))
	}
	if in.Goal != nil && len([]rune(*in.Goal)) > 10000 {
		*issues = append(*issues, issue("goal", "goal is too long"))
	}
	validateNonEmptyStrings(in.Constraints, 50, 1000, "constraints", issues)
	validateNonEmptyStrings(in.AcceptanceCriteria, 50, 1000, "acceptance_criteria", issues)
	if !ptrIntInRange(in.Priority, 0, 100) {
		*issues = append(*issues, issue("priority", "priority must be between 0 and 100"))
	}
	if !ptrFloatInRange(in.Value, 0, 1_000_000) {
		*issues = append(*issues, issue("value", "value must be between 0 and 1000000"))
	}
	if in.DeadlineAt != nil && *in.DeadlineAt != "" {
		parseTimestampField(*in.DeadlineAt, "deadline_at", issues)
	}
	validateNonEmptyStrings(in.Capabilities, 50, 0, "capabilities", issues)
	validateContextNeeds(in.ContextNeeds, "context_needs", issues)
	validateNonEmptyStrings(in.Dependencies, 100, 0, "dependencies", issues)
	if in.WriteScope != nil {
		validateNonEmptyStrings(*in.WriteScope, 200, 0, "write_scope", issues)
	}
	if in.Verification != nil {
		validateVerificationStrict(*in.Verification, "verification", issues)
	}
	if !ptrIntInRange(in.MaxFailures, 1, 20) {
		*issues = append(*issues, issue("max_failures", "must be between 1 and 20"))
	}
}

func validateTaskPatch(in domain.TaskPatchInput, issues *[]validationIssue) {
	if in.Title != nil && !validLen(*in.Title, 1, 500) {
		*issues = append(*issues, issue("title", "title must be 1..500 chars"))
	}
	if in.Goal != nil && len([]rune(*in.Goal)) > 10000 {
		*issues = append(*issues, issue("goal", "goal is too long"))
	}
	if in.Constraints != nil {
		validateNonEmptyStrings(*in.Constraints, 50, 1000, "constraints", issues)
	}
	if in.AcceptanceCriteria != nil {
		validateNonEmptyStrings(*in.AcceptanceCriteria, 50, 1000, "acceptance_criteria", issues)
	}
	if !ptrIntInRange(in.Priority, 0, 100) {
		*issues = append(*issues, issue("priority", "priority must be between 0 and 100"))
	}
	if !ptrFloatInRange(in.Value, 0, 1_000_000) {
		*issues = append(*issues, issue("value", "value must be between 0 and 1000000"))
	}
	if len(in.DeadlineAt) > 0 && !rawIsNull(in.DeadlineAt) {
		var ts string
		if err := json.Unmarshal(in.DeadlineAt, &ts); err != nil {
			*issues = append(*issues, issue("deadline_at", "deadline_at must be a string or null"))
		} else {
			parseTimestampField(ts, "deadline_at", issues)
		}
	}
	if in.Capabilities != nil {
		validateNonEmptyStrings(*in.Capabilities, 50, 0, "capabilities", issues)
	}
	if in.ContextNeeds != nil {
		validateContextNeeds(*in.ContextNeeds, "context_needs", issues)
	}
	if in.Dependencies != nil {
		validateNonEmptyStrings(*in.Dependencies, 100, 0, "dependencies", issues)
	}
	if in.WriteScope != nil {
		validateNonEmptyStrings(*in.WriteScope, 200, 0, "write_scope", issues)
	}
	if in.Verification != nil {
		validateVerificationStrict(*in.Verification, "verification", issues)
	}
	if !ptrIntInRange(in.MaxFailures, 1, 20) {
		*issues = append(*issues, issue("max_failures", "must be between 1 and 20"))
	}
}

func validateArtifactInput(in domain.ArtifactVersionInput, fields map[string]json.RawMessage, issues *[]validationIssue) {
	if !validLen(in.Ref, 1, 10000) {
		*issues = append(*issues, issue("ref", "ref is required"))
	}
	if !validLen(in.Version, 1, 1000) {
		*issues = append(*issues, issue("version", "version is required"))
	}
	if !hasField(fields, "size_tokens") {
		*issues = append(*issues, issue("size_tokens", "size_tokens is required"))
	}
	if in.SizeTokens < 0 || in.SizeTokens > 100_000_000 {
		*issues = append(*issues, issue("size_tokens", "size_tokens must be between 0 and 100000000"))
	}
	kind := in.Kind
	if kind == "" {
		kind = "file"
	}
	switch kind {
	case "file", "symbol", "diff", "doc", "issue", "test_result", "note", "dataset", "other":
	default:
		*issues = append(*issues, issue("kind", "invalid artifact kind"))
	}
	trust := in.Trust
	if trust == "" {
		trust = "source_code"
	}
	switch trust {
	case "source_code", "user_input", "external", "derived", "system":
	default:
		*issues = append(*issues, issue("trust", "invalid trust value"))
	}
	if in.ContentURI != nil && *in.ContentURI == "" {
		*issues = append(*issues, issue("content_uri", "content_uri must not be empty"))
	}
	if in.ContentType != nil && *in.ContentType == "" {
		*issues = append(*issues, issue("content_type", "content_type must not be empty"))
	}
	if len(in.ACL) > 100 {
		*issues = append(*issues, issue("acl", "at most 100 acl entries are allowed"))
	}
	for _, a := range in.ACL {
		if a == "" {
			*issues = append(*issues, issue("acl", "acl entries must be non-empty"))
		}
	}
}

// ---------- Pool routes ----------

func (a *App) registerPoolRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/pools", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.PoolCreateInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validatePoolCreate(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.CreatePool(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusCreated, view)
	}))

	mux.HandleFunc("GET /v1/pools", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		limit, err := queryLimit(r, 50)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.ListPools(r.Context(), auth.WorkspaceID, limit, r.URL.Query().Get("cursor"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/pools/{poolId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetPool(r.Context(), auth.WorkspaceID, r.PathValue("poolId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("PATCH /v1/pools/{poolId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		rev, err := parseIfMatch(r)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var in domain.PoolPatchInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validatePoolPatch(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.UpdatePool(r.Context(), auth.WorkspaceID, r.PathValue("poolId"), in, rev)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))
}

// ---------- Task routes ----------

func (a *App) registerTaskRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/tasks", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.TaskCreateInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateTaskCreate(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.CreateTask(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusCreated, view)
	}))

	mux.HandleFunc("GET /v1/tasks", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		limit, err := queryLimit(r, 50)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		filters := map[string]string{
			"pool_id":     r.URL.Query().Get("pool_id"),
			"status":      r.URL.Query().Get("status"),
			"capability":  r.URL.Query().Get("capability"),
			"source":      r.URL.Query().Get("source"),
			"external_id": r.URL.Query().Get("external_id"),
		}
		if status := filters["status"]; status != "" {
			switch status {
			case "blocked", "ready", "leased", "verification_pending", "done", "failed", "cancelled":
			default:
				a.writeError(w, r, validationFailed([]validationIssue{issue("status", "invalid task status")}))
				return
			}
		}
		out, err := a.Svc.ListTasks(r.Context(), auth.WorkspaceID, filters, limit, r.URL.Query().Get("cursor"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/tasks/{taskId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetTask(r.Context(), auth.WorkspaceID, r.PathValue("taskId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("PATCH /v1/tasks/{taskId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		rev, err := parseIfMatch(r)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var in domain.TaskPatchInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateTaskPatch(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.PatchTask(r.Context(), auth.WorkspaceID, r.PathValue("taskId"), in, rev)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("POST /v1/tasks/{taskId}/cancel", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.CancelInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if len([]rune(in.Reason)) > 1000 {
			issues = append(issues, issue("reason", "reason is too long"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.CancelTask(r.Context(), auth.WorkspaceID, r.PathValue("taskId"), in.Reason)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))
}

// ---------- Artifact routes ----------

func (a *App) registerArtifactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/artifacts/versions", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.ArtifactVersionInput
		fields, err := decodeStrict(r, &in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateArtifactInput(in, fields, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.RegisterArtifactVersion(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/artifacts/{artifactId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetArtifact(r.Context(), auth.WorkspaceID, r.PathValue("artifactId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("GET /v1/artifacts/{artifactId}/versions/{version}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetArtifactVersionMeta(r.Context(), auth.WorkspaceID, r.PathValue("artifactId"), r.PathValue("version"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))
}

// serviceAuthT aliases service.Auth for concise handler signatures.
type serviceAuthT = service.Auth

var _ = strings.TrimSpace
var _ = service.Auth{}
