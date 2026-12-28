package httpapi

import (
	"net/http"

	"github.com/context-broker/context-broker/internal/domain"
)

// registerHandoffRoutes exposes session retirement and handoff package APIs:
//
//	POST /v1/sessions/{sessionId}/handoff
//	GET  /v1/handoffs/{handoffId}
//
// A handoff captures the compact state of a session (frame, artifact versions,
// recent completed tasks, budget) and by default creates a fresh replacement
// session and retires the source session in one transaction.
func (a *App) registerHandoffRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/sessions/{sessionId}/handoff", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.HandoffInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if len([]rune(in.Reason)) > 1000 {
			issues = append(issues, issue("reason", "reason must be at most 1000 chars"))
		}
		if len([]rune(in.Notes)) > 4000 {
			issues = append(issues, issue("notes", "notes must be at most 4000 chars"))
		}
		if len(in.EvidenceRefs) > 50 {
			issues = append(issues, issue("evidence_refs", "evidence_refs must contain at most 50 items"))
		}
		for i, ref := range in.EvidenceRefs {
			if len([]rune(ref)) > 1000 {
				issues = append(issues, issue("evidence_refs["+itoa(i)+"]", "evidence_ref must be at most 1000 chars"))
			}
		}
		if in.ContextWindowTokens != nil && (*in.ContextWindowTokens < 1000 || *in.ContextWindowTokens > 10_000_000) {
			issues = append(issues, issue("context_window_tokens", "context_window_tokens must be between 1000 and 10000000"))
		}
		if in.ReservedOutputTokens != nil && *in.ReservedOutputTokens < 0 {
			issues = append(issues, issue("reserved_output_tokens", "reserved_output_tokens must be >= 0"))
		}
		if in.ContextWindowTokens != nil && in.ReservedOutputTokens != nil && *in.ReservedOutputTokens >= *in.ContextWindowTokens {
			issues = append(issues, issue("reserved_output_tokens", "reserved_output_tokens must be less than context_window_tokens"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.CreateHandoff(r.Context(), auth, r.PathValue("sessionId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusCreated, out)
	}))

	mux.HandleFunc("GET /v1/handoffs/{handoffId}", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		out, err := a.Svc.GetHandoff(r.Context(), auth, r.PathValue("handoffId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
