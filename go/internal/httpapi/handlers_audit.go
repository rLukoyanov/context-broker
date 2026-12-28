package httpapi

import (
	"net/http"

	"github.com/context-broker/context-broker/internal/domain"
)

// registerAuditRoutes exposes admin audit and retention endpoints:
//
//	GET  /v1/audit-log                list recorded admin mutations (newest first)
//	POST /v1/maintenance/retention    purge/count old decisions, usage, audit rows and expired idempotency keys
func (a *App) registerAuditRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/audit-log", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		limit, err := queryLimitInRange(r, 50, 100)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		q := r.URL.Query()
		out, err := a.Svc.ListAuditLog(r.Context(), auth.WorkspaceID, map[string]string{
			"action": q.Get("action"), "actor_type": q.Get("actor_type"),
		}, limit, q.Get("cursor"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST /v1/maintenance/retention", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.RetentionInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateDays := func(field string, p *int) {
			if p != nil && (*p < 1 || *p > 3650) {
				issues = append(issues, issue(field, field+" must be between 1 and 3650"))
			}
		}
		validateDays("decisions_older_than_days", in.DecisionsOlderThanDays)
		validateDays("usage_older_than_days", in.UsageOlderThanDays)
		validateDays("audit_older_than_days", in.AuditOlderThanDays)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.RunRetention(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
