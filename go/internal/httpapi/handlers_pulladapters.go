package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/context-broker/context-broker/internal/adapters"
	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

// normalizePullAdapterInput validates the adapter through adapters.NormalizeConfig
// (connector defaults, type/method/body rules, URL/name/source checks) and
// returns the canonical input to persist. Header omission is preserved so an
// update with no headers keeps stored secrets.
func normalizePullAdapterInput(in domain.PullAdapterInput) (domain.PullAdapterInput, error) {
	headersProvided := in.Headers != nil
	cfg := adapters.HTTPConfig{
		Name: in.Name, Type: in.Type, PoolID: in.PoolID, URL: in.URL, Path: in.Path, Method: in.Method,
		Headers: in.Headers, Body: in.Body, IntervalSeconds: in.IntervalSeconds, TimeoutSeconds: in.TimeoutSeconds,
		TasksPath: in.TasksPath, Source: in.Source, FieldMap: in.FieldMap, Defaults: in.Defaults, Enabled: in.Enabled,
	}
	normalized, err := adapters.NormalizeConfig(adapters.Config{Adapters: []adapters.HTTPConfig{cfg}})
	if err != nil {
		return in, validationFailed([]validationIssue{issue("adapter", err.Error())})
	}
	n := normalized.Adapters[0]
	out := domain.PullAdapterInput{
		Name: n.Name, Type: n.Type, PoolID: n.PoolID, URL: n.URL, Path: n.Path, Method: n.Method, Body: n.Body,
		IntervalSeconds: n.IntervalSeconds, TimeoutSeconds: n.TimeoutSeconds, TasksPath: n.TasksPath,
		Source: n.Source, FieldMap: n.FieldMap, Defaults: n.Defaults, Enabled: n.Enabled,
	}
	if headersProvided {
		if n.Headers == nil {
			n.Headers = map[string]string{}
		}
		out.Headers = n.Headers
	}
	return out, nil
}

func (a *App) syncPullAdapters(ctx context.Context) {
	if a.Adapters == nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := a.Adapters.Sync(syncCtx); err != nil {
		slog.Warn("pull adapter sync failed", "error", err)
	}
}

// registerPullAdapterRoutes exposes CRUD + run-now for DB-managed pull
// adapters (admin auth):
//
//	POST   /v1/adapters/pull                 create adapter (normalized config)
//	GET    /v1/adapters/pull                 list stored adapters (safe views)
//	GET    /v1/adapters/pull/{adapterId}     get one adapter
//	PUT    /v1/adapters/pull/{adapterId}     replace config (omitted headers are kept)
//	DELETE /v1/adapters/pull/{adapterId}     delete adapter (stops polling)
//	POST   /v1/adapters/pull/{adapterId}/run run one poll synchronously
func (a *App) registerPullAdapterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/adapters/pull", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.PullAdapterInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		normalized, err := normalizePullAdapterInput(in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.CreatePullAdapter(r.Context(), auth.WorkspaceID, normalized)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.syncPullAdapters(r.Context())
		a.writeJSON(w, http.StatusCreated, view)
	}))

	mux.HandleFunc("GET /v1/adapters/pull", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		items, err := a.Svc.ListPullAdapters(r.Context(), auth.WorkspaceID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("GET /v1/adapters/pull/{adapterId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetPullAdapter(r.Context(), auth.WorkspaceID, r.PathValue("adapterId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("PUT /v1/adapters/pull/{adapterId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.PullAdapterInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		normalized, err := normalizePullAdapterInput(in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.UpdatePullAdapter(r.Context(), auth.WorkspaceID, r.PathValue("adapterId"), normalized)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.syncPullAdapters(r.Context())
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("DELETE /v1/adapters/pull/{adapterId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		id := r.PathValue("adapterId")
		if err := a.Svc.DeletePullAdapter(r.Context(), auth.WorkspaceID, id); err != nil {
			a.writeError(w, r, err)
			return
		}
		a.syncPullAdapters(r.Context())
		a.writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
	}))

	mux.HandleFunc("POST /v1/adapters/pull/{adapterId}/run", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		id := r.PathValue("adapterId")
		if _, err := a.Svc.GetPullAdapter(r.Context(), auth.WorkspaceID, id); err != nil {
			a.writeError(w, r, err)
			return
		}
		if a.Adapters == nil {
			a.writeError(w, r, apperr.New("ADAPTER_MANAGER_UNAVAILABLE", "Pull adapter manager is not running", http.StatusServiceUnavailable, nil, false))
			return
		}
		status, err := a.Adapters.PollNow(r.Context(), auth.WorkspaceID, id)
		if err != nil {
			if errors.Is(err, adapters.ErrAdapterNotFound) {
				a.writeError(w, r, apperr.Conflict("ADAPTER_NOT_SYNCED", "Pull adapter is not registered in the running manager yet", map[string]any{"adapter_id": id}))
				return
			}
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, status)
	}))
}
