package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/context-broker/context-broker/internal/domain"
)

func validateCompleteInput(in domain.CompleteTaskInput, fields map[string]json.RawMessage, issues *[]validationIssue) {
	if in.FencingToken < 1 {
		*issues = append(*issues, issue("fencing_token", "fencing_token must be >= 1"))
	}
	if !hasField(fields, "summary") || !validLen(in.Summary, 1, 4000) {
		*issues = append(*issues, issue("summary", "summary is required and must be 1..4000 chars"))
	}
	if in.Verification != nil {
		validateChecks(in.Verification.Checks, "verification.checks", issues)
	}
	if len(in.ArtifactsTouched) > 200 {
		*issues = append(*issues, issue("artifacts_touched", "at most 200 artifacts_touched items are allowed"))
	}
	for i, t := range in.ArtifactsTouched {
		p := "artifacts_touched[" + itoa(i) + "]"
		if t.ToVersion == "" {
			*issues = append(*issues, issue(p+".to_version", "to_version is required"))
		}
		switch t.Change {
		case "modified", "created", "deleted":
		default:
			*issues = append(*issues, issue(p+".change", "change must be modified, created, or deleted"))
		}
	}
	if in.Usage != nil {
		validateUsage(*in.Usage, "usage", issues)
	}
}

func validateFailInput(in domain.FailTaskInput, fields map[string]json.RawMessage, issues *[]validationIssue) {
	if in.FencingToken < 1 {
		*issues = append(*issues, issue("fencing_token", "fencing_token must be >= 1"))
	}
	switch in.FailureClass {
	case "mechanical", "approach", "blocked_external", "user_cancelled", "context_lost", "other":
	default:
		*issues = append(*issues, issue("failure_class", "invalid failure_class"))
	}
	if !hasField(fields, "summary") || !validLen(in.Summary, 1, 4000) {
		*issues = append(*issues, issue("summary", "summary is required and must be 1..4000 chars"))
	}
	if len(in.EvidenceRefs) > 50 {
		*issues = append(*issues, issue("evidence_refs", "at most 50 evidence_refs are allowed"))
	}
	for _, r := range in.EvidenceRefs {
		if len([]rune(r)) > 1000 {
			*issues = append(*issues, issue("evidence_refs", "evidence ref is too long"))
		}
	}
}

func validateReleaseInput(in domain.ReleaseTaskInput, issues *[]validationIssue) {
	if in.FencingToken < 1 {
		*issues = append(*issues, issue("fencing_token", "fencing_token must be >= 1"))
	}
	switch in.Reason {
	case "budget", "context_lost", "user_cancel", "other":
	default:
		*issues = append(*issues, issue("reason", "reason must be budget, context_lost, user_cancel, or other"))
	}
	if len([]rune(in.Summary)) > 4000 {
		*issues = append(*issues, issue("summary", "summary is too long"))
	}
}

func validateHeartbeatInput(in domain.HeartbeatInput, issues *[]validationIssue) {
	if in.FencingToken < 1 {
		*issues = append(*issues, issue("fencing_token", "fencing_token must be >= 1"))
	}
	if in.ExtendSeconds != nil && (*in.ExtendSeconds < 1 || *in.ExtendSeconds > 604800) {
		*issues = append(*issues, issue("extend_seconds", "extend_seconds must be between 1 and 604800"))
	}
}

func validateVerificationInput(in domain.VerificationInput, fields map[string]json.RawMessage, issues *[]validationIssue) {
	if !hasField(fields, "status") || (in.Status != "passed" && in.Status != "failed") {
		*issues = append(*issues, issue("status", "status must be passed or failed"))
	}
	if in.Summary != nil && len([]rune(*in.Summary)) > 4000 {
		*issues = append(*issues, issue("summary", "summary is too long"))
	}
	if len(in.EvidenceRefs) > 50 {
		*issues = append(*issues, issue("evidence_refs", "at most 50 evidence_refs are allowed"))
	}
	for _, r := range in.EvidenceRefs {
		if len([]rune(r)) > 1000 {
			*issues = append(*issues, issue("evidence_refs", "evidence ref is too long"))
		}
	}
	validateChecks(in.Checks, "checks", issues)
	if in.Reviewer != nil && len([]rune(*in.Reviewer)) > 200 {
		*issues = append(*issues, issue("reviewer", "reviewer is too long"))
	}
}

func (a *App) registerLeaseRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/leases/{leaseId}", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetLeaseForAuth(r.Context(), auth, r.PathValue("leaseId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("POST /v1/leases/{leaseId}/heartbeat", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.HeartbeatInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateHeartbeatInput(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		reqID, err := requestIDFrom(r, in.RequestID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.HeartbeatLease(r.Context(), auth, r.PathValue("leaseId"), in, reqID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))

	mux.HandleFunc("POST /v1/leases/{leaseId}/complete", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.CompleteTaskInput
		fields, err := decodeStrict(r, &in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateCompleteInput(in, fields, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		reqID, err := requestIDFrom(r, in.RequestID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.CompleteLease(r.Context(), auth, r.PathValue("leaseId"), in, reqID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))

	mux.HandleFunc("POST /v1/leases/{leaseId}/fail", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.FailTaskInput
		fields, err := decodeStrict(r, &in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateFailInput(in, fields, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		reqID, err := requestIDFrom(r, in.RequestID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.FailLease(r.Context(), auth, r.PathValue("leaseId"), in, reqID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))

	mux.HandleFunc("POST /v1/leases/{leaseId}/release", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.ReleaseTaskInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateReleaseInput(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		reqID, err := requestIDFrom(r, in.RequestID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.ReleaseLease(r.Context(), auth, r.PathValue("leaseId"), in, reqID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))

	mux.HandleFunc("POST /v1/tasks/{taskId}/verifications", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.VerificationInput
		fields, err := decodeStrict(r, &in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateVerificationInput(in, fields, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.VerifyTask(r.Context(), auth.WorkspaceID, r.PathValue("taskId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))
}

func (a *App) registerDecisionAndMetricRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/decisions/{decisionId}", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetDecision(r.Context(), auth, r.PathValue("decisionId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("GET /v1/sessions/{sessionId}/decisions", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		limit, err := queryLimit(r, 20)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.ListSessionDecisions(r.Context(), auth, r.PathValue("sessionId"), limit, r.URL.Query().Get("cursor"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/experiments/status", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		out, err := a.Svc.GetExperimentStatus(r.Context(), auth.WorkspaceID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/metrics/p-success-model", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		out, err := a.Svc.GetPSuccessModel(r.Context(), auth.WorkspaceID, r.URL.Query().Get("pool_id"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/metrics/savings", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		q := r.URL.Query()
		query := map[string]string{
			"from":    q.Get("from"),
			"to":      q.Get("to"),
			"pool_id": q.Get("pool_id"),
		}
		out, err := a.Svc.GetSavingsSummary(r.Context(), auth.WorkspaceID, query)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/metrics/experiments", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		q := r.URL.Query()
		query := map[string]string{
			"from":    q.Get("from"),
			"to":      q.Get("to"),
			"pool_id": q.Get("pool_id"),
		}
		out, err := a.Svc.GetExperimentSummary(r.Context(), auth.WorkspaceID, query)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/metrics/summary", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		q := r.URL.Query()
		query := map[string]string{
			"from":                   q.Get("from"),
			"to":                     q.Get("to"),
			"pool_id":                q.Get("pool_id"),
			"verification_assurance": q.Get("verification_assurance"),
		}
		out, err := a.Svc.GetMetricsSummary(r.Context(), auth.WorkspaceID, query)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
