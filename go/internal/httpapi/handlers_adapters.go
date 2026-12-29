package httpapi

import (
	"net/http"
	"strings"

	"github.com/context-broker/context-broker/internal/adapters"
	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

const defaultHTTPAdapterSource = "http"

// validAdapterSourceName mirrors service validation so HTTP adapter payloads
// get precise path-scoped validation errors before hitting the service.
func validAdapterSourceName(source string) bool {
	if len([]rune(source)) < 1 || len([]rune(source)) > 100 {
		return false
	}
	for _, r := range source {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == ':' {
			continue
		}
		return false
	}
	return true
}

func externalToTaskCreate(in domain.ExternalTaskInput) domain.TaskCreateInput {
	return domain.TaskCreateInput{
		PoolID: in.PoolID, Title: in.Title, Goal: in.Goal,
		Constraints: in.Constraints, AcceptanceCriteria: in.AcceptanceCriteria,
		Priority: in.Priority, Value: in.Value, DeadlineAt: in.DeadlineAt,
		Capabilities: in.Capabilities, ContextNeeds: in.ContextNeeds,
		Dependencies: in.Dependencies, WriteScope: in.WriteScope,
		Verification: in.Verification, MaxFailures: in.MaxFailures, Metadata: in.Metadata,
		AutoProfile: in.AutoProfile,
	}
}

func prefixIssues(prefix string, issues []validationIssue) []validationIssue {
	if prefix == "" {
		return issues
	}
	out := make([]validationIssue, 0, len(issues))
	for _, iss := range issues {
		path := strings.TrimSuffix(prefix, ".")
		if iss.Path != "" {
			path = path + "." + iss.Path
		}
		out = append(out, validationIssue{Path: path, Message: iss.Message, Code: iss.Code})
	}
	return out
}

// validateExternalTask validates one adapter task, fills the default source
// into in.Source, and reuses the control-plane task field validation.
func validateExternalTask(in *domain.ExternalTaskInput, defaultSource, prefix string, issues *[]validationIssue) {
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = strings.TrimSpace(defaultSource)
	}
	if source == "" {
		source = defaultHTTPAdapterSource
	}
	in.Source = source
	if !validAdapterSourceName(source) {
		*issues = append(*issues, issue(prefix+"source", "source must match [A-Za-z0-9_.:-]{1,100}"))
	}
	if len([]rune(in.ExternalID)) > 500 {
		*issues = append(*issues, issue(prefix+"external_id", "external_id must be at most 500 chars"))
	}
	if len([]rune(in.ExternalURL)) > 2000 {
		*issues = append(*issues, issue(prefix+"external_url", "external_url must be at most 2000 chars"))
	}
	var taskIssues []validationIssue
	validateTaskCreate(externalToTaskCreate(*in), &taskIssues)
	*issues = append(*issues, prefixIssues(prefix, taskIssues)...)
}

func appErrorBody(err error) map[string]any {
	ae, ok := apperr.As(err)
	if !ok {
		return map[string]any{"code": "INTERNAL", "message": "Internal server error", "retryable": true}
	}
	body := map[string]any{"code": ae.Code, "message": ae.Message, "retryable": ae.Retryable}
	if len(ae.Details) > 0 {
		body["details"] = ae.Details
	}
	return body
}

type adapterCancelInput struct {
	Source     string `json:"source"`
	ExternalID string `json:"external_id"`
	Reason     string `json:"reason"`
}

// registerAdapterRoutes exposes the generic HTTP task adapters (admin auth):
//
//	POST /v1/adapters/http/tasks          upsert one external task
//	POST /v1/adapters/http/tasks/batch    upsert up to 200 external tasks
//	POST /v1/adapters/http/tasks/cancel   cancel a task by (source, external_id)
//	GET  /v1/adapters                     configured pull adapters + their status
//
// Push endpoints work without any configuration: any system that can send
// JSON over HTTP can supply tasks. Configured pull adapters (CB_ADAPTERS_FILE /
// CB_ADAPTERS_JSON) are reported by GET /v1/adapters.
func (a *App) registerAdapterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/adapters/http/tasks", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.ExternalTaskInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateExternalTask(&in, defaultHTTPAdapterSource, "", &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, action, err := a.Svc.UpsertExternalTask(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		status := http.StatusOK
		if action == "created" {
			status = http.StatusCreated
		}
		a.writeJSON(w, status, map[string]any{"action": action, "task": view})
	}))

	mux.HandleFunc("POST /v1/adapters/http/tasks/batch", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.ExternalTaskBatchInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if len(in.Tasks) < 1 || len(in.Tasks) > 200 {
			issues = append(issues, issue("tasks", "tasks must contain 1..200 items"))
		}
		if in.Source != "" && !validAdapterSourceName(strings.TrimSpace(in.Source)) {
			issues = append(issues, issue("source", "source must match [A-Za-z0-9_.:-]{1,100}"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}

		results := make([]map[string]any, 0, len(in.Tasks))
		created, updated, unchanged, failed := 0, 0, 0, 0
		for i := range in.Tasks {
			item := &in.Tasks[i]
			itemPrefix := "tasks[" + itoa(i) + "]."
			var itemIssues []validationIssue
			validateExternalTask(item, in.Source, itemPrefix, &itemIssues)
			if len(itemIssues) > 0 {
				failed++
				results = append(results, map[string]any{
					"index": i, "external_id": item.ExternalID, "action": "failed",
					"error": appErrorBody(validationFailed(itemIssues)),
				})
				continue
			}
			view, action, err := a.Svc.UpsertExternalTask(r.Context(), auth.WorkspaceID, *item)
			if err != nil {
				failed++
				results = append(results, map[string]any{
					"index": i, "external_id": item.ExternalID, "action": "failed",
					"error": appErrorBody(err),
				})
				continue
			}
			switch action {
			case "created":
				created++
			case "updated":
				updated++
			default:
				unchanged++
			}
			results = append(results, map[string]any{
				"index": i, "external_id": item.ExternalID, "action": action, "task": view,
			})
		}
		a.writeJSON(w, http.StatusOK, map[string]any{
			"results": results, "created": created, "updated": updated, "unchanged": unchanged, "failed": failed,
		})
	}))

	mux.HandleFunc("POST /v1/adapters/http/tasks/cancel", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in adapterCancelInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		in.Source = strings.TrimSpace(in.Source)
		if in.Source != "" && !validAdapterSourceName(in.Source) {
			issues = append(issues, issue("source", "source must match [A-Za-z0-9_.:-]{1,100}"))
		}
		if !validLen(in.ExternalID, 1, 500) {
			issues = append(issues, issue("external_id", "external_id is required and must be at most 500 chars"))
		}
		if len([]rune(in.Reason)) > 1000 {
			issues = append(issues, issue("reason", "reason is too long"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.CancelExternalTask(r.Context(), auth.WorkspaceID, in.Source, in.ExternalID, in.Reason)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, map[string]any{"task": view})
	}))

	mux.HandleFunc("GET /v1/adapters", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		statuses := []adapters.Status{}
		if a.Adapters != nil {
			statuses = a.Adapters.Statuses()
		}
		// Ensure stored adapters are visible even if the manager is nil or has
		// not synced them yet (for example in a read-only API process).
		seen := map[string]bool{}
		for _, st := range statuses {
			if st.ID != "" {
				seen[st.ID] = true
			}
		}
		if a.Svc != nil {
			if views, err := a.Svc.ListPullAdapters(r.Context(), auth.WorkspaceID); err == nil {
				for _, v := range views {
					if seen[v.ID] {
						continue
					}
					statuses = append(statuses, adapters.Status{
						ID: v.ID, Managed: true, Name: v.Name, Type: v.Type, PoolID: v.PoolID,
						URL: v.URL, Path: v.Path, Source: v.Source, Enabled: v.Enabled, IntervalSeconds: v.IntervalSeconds,
					})
				}
			}
		}
		a.writeJSON(w, http.StatusOK, map[string]any{
			"adapters": statuses,
			"endpoints": map[string]any{
				"http_push":    "POST /v1/adapters/http/tasks",
				"http_batch":   "POST /v1/adapters/http/tasks/batch",
				"http_cancel":  "POST /v1/adapters/http/tasks/cancel",
				"pull_list":    "GET /v1/adapters/pull",
				"pull_create":  "POST /v1/adapters/pull",
				"pull_update":  "PUT /v1/adapters/pull/{id}",
				"pull_delete":  "DELETE /v1/adapters/pull/{id}",
				"pull_run":     "POST /v1/adapters/pull/{id}/run",
				"tasks_filter": "GET /v1/tasks?source=<source>&external_id=<id>",
			},
		})
	}))
}
