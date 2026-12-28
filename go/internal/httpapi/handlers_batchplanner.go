package httpapi

import (
	"net/http"

	"github.com/context-broker/context-broker/internal/domain"
)

// registerBatchPlannerRoutes exposes the batch planner planning API:
//
//	POST /v1/batch-planner/plan
//
// Admin-only preview: computes a global "next wave" assignment of ready tasks
// to sessions (greedy + local search). It does not create leases or mutate
// task/session state.
func (a *App) registerBatchPlannerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/batch-planner/plan", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.BatchPlanInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if len(in.PoolIDs) > 100 {
			issues = append(issues, issue("pool_ids", "pool_ids must contain at most 100 items"))
		}
		for i, id := range in.PoolIDs {
			if !validLen(id, 1, 1000) {
				issues = append(issues, issue("pool_ids["+itoa(i)+"]", "pool id must be 1..1000 chars"))
			}
		}
		if len(in.SessionIDs) > 200 {
			issues = append(issues, issue("session_ids", "session_ids must contain at most 200 items"))
		}
		for i, id := range in.SessionIDs {
			if !validLen(id, 1, 1000) {
				issues = append(issues, issue("session_ids["+itoa(i)+"]", "session id must be 1..1000 chars"))
			}
		}
		if in.MaxSessions != nil && (*in.MaxSessions < 1 || *in.MaxSessions > 200) {
			issues = append(issues, issue("max_sessions", "max_sessions must be between 1 and 200"))
		}
		if in.MaxTasks != nil && (*in.MaxTasks < 1 || *in.MaxTasks > 1000) {
			issues = append(issues, issue("max_tasks", "max_tasks must be between 1 and 1000"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.BatchPlan(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
