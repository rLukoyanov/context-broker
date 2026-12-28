package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/context-broker/context-broker/internal/domain"
)

func validateAgent(agent domain.SessionAgent, issues *[]validationIssue) {
	if !validLen(agent.Key, 1, 100) {
		*issues = append(*issues, issue("agent.key", "key must be 1..100 chars"))
	}
	if !validLen(agent.Name, 1, 200) {
		*issues = append(*issues, issue("agent.name", "name must be 1..200 chars"))
	}
	if len(agent.Capabilities) > 50 {
		*issues = append(*issues, issue("agent.capabilities", "at most 50 capabilities are allowed"))
	}
	for _, c := range agent.Capabilities {
		if c == "" {
			*issues = append(*issues, issue("agent.capabilities", "capabilities must be non-empty"))
		}
	}
	if !validLen(agent.Provider, 1, 100) {
		*issues = append(*issues, issue("agent.provider", "provider must be 1..100 chars"))
	}
	if !validLen(agent.Model, 1, 200) {
		*issues = append(*issues, issue("agent.model", "model must be 1..200 chars"))
	}
	if len([]rune(agent.AccountScope)) > 200 {
		*issues = append(*issues, issue("agent.account_scope", "account_scope is too long"))
	}
}

func validateFrame(raw json.RawMessage, path string, issues *[]validationIssue) {
	if len(raw) == 0 || rawIsNull(raw) {
		return
	}
	var frame struct {
		ID         *string `json:"id"`
		Version    *string `json:"version"`
		PrefixHash *string `json:"prefix_hash"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&frame); err != nil {
		*issues = append(*issues, issue(path, "frame must contain only id, version, prefix_hash"))
		return
	}
	if frame.ID == nil || *frame.ID == "" {
		*issues = append(*issues, issue(path+".id", "id is required"))
	}
	if frame.Version == nil || *frame.Version == "" {
		*issues = append(*issues, issue(path+".version", "version is required"))
	}
	if frame.PrefixHash != nil && *frame.PrefixHash == "" {
		*issues = append(*issues, issue(path+".prefix_hash", "prefix_hash must not be empty"))
	}
}

func validateManifestEntries(entries []domain.ManifestEntryInput, maxEntries int, path string, issues *[]validationIssue) {
	if len(entries) > maxEntries {
		*issues = append(*issues, issue(path, "too many manifest entries"))
	}
	for i, e := range entries {
		p := path + "[" + itoa(i) + "]"
		if !validLen(e.ArtifactID, 1, 1000) {
			*issues = append(*issues, issue(p+".artifact_id", "artifact_id is required"))
		}
		if !validLen(e.Version, 1, 1000) {
			*issues = append(*issues, issue(p+".version", "version is required"))
		}
		switch e.State {
		case "in_context", "seen", "stale", "unknown":
		default:
			*issues = append(*issues, issue(p+".state", "invalid state"))
		}
		if e.Position != nil {
			switch *e.Position {
			case "prefix", "history", "tail", "unknown":
			default:
				*issues = append(*issues, issue(p+".position", "invalid position"))
			}
		}
		if e.Tokens < 0 {
			*issues = append(*issues, issue(p+".tokens", "tokens must be >= 0"))
		}
		if e.Cache != nil {
			if e.Cache.State != nil {
				switch *e.Cache.State {
				case "hot", "warm", "cold", "unknown":
				default:
					*issues = append(*issues, issue(p+".cache.state", "invalid cache state"))
				}
			}
			if e.Cache.Confidence != nil && (*e.Cache.Confidence < 0 || *e.Cache.Confidence > 1) {
				*issues = append(*issues, issue(p+".cache.confidence", "confidence must be 0..1"))
			}
		}
		if e.LastTurn != nil && *e.LastTurn < 0 {
			*issues = append(*issues, issue(p+".last_turn", "last_turn must be >= 0"))
		}
		if e.LastReadAt != nil && *e.LastReadAt != "" {
			if _, err := time.Parse(time.RFC3339, *e.LastReadAt); err != nil {
				*issues = append(*issues, issue(p+".last_read_at", "invalid timestamp"))
			}
		}
	}
}

func validateSessionCreate(in domain.SessionCreateInput, fields map[string]json.RawMessage, issues *[]validationIssue) {
	if !hasField(fields, "agent") {
		*issues = append(*issues, issue("agent", "agent is required"))
	}
	validateAgent(in.Agent, issues)
	if !hasField(fields, "pool_ids") || len(in.PoolIDs) == 0 {
		*issues = append(*issues, issue("pool_ids", "at least one pool_id is required"))
	}
	if len(in.PoolIDs) > 50 {
		*issues = append(*issues, issue("pool_ids", "at most 50 pool_ids are allowed"))
	}
	for _, id := range in.PoolIDs {
		if id == "" {
			*issues = append(*issues, issue("pool_ids", "pool_ids must be non-empty"))
		}
	}
	if len(in.ACLSubjects) > 100 {
		*issues = append(*issues, issue("acl_subjects", "at most 100 acl_subjects are allowed"))
	}
	for _, s := range in.ACLSubjects {
		if s == "" {
			*issues = append(*issues, issue("acl_subjects", "acl_subjects must be non-empty"))
		}
	}
	if in.ContextWindowTokens < 1000 || in.ContextWindowTokens > 10_000_000 {
		*issues = append(*issues, issue("context_window_tokens", "context_window_tokens must be between 1000 and 10000000"))
	}
	if in.ReservedOutputTokens != nil && *in.ReservedOutputTokens < 0 {
		*issues = append(*issues, issue("reserved_output_tokens", "must be >= 0"))
	}
	if in.TelemetryMode != nil {
		switch *in.TelemetryMode {
		case "gateway", "hooks", "sdk", "snapshot", "tools", "self_report":
		default:
			*issues = append(*issues, issue("telemetry_mode", "invalid telemetry_mode"))
		}
	}
	if in.SchedulerPolicy != nil {
		switch *in.SchedulerPolicy {
		case "context", "baseline", "shadow", "auto":
		default:
			*issues = append(*issues, issue("scheduler_policy", "scheduler_policy must be context, baseline, shadow, or auto"))
		}
	}
	validateFrame(in.Frame, "frame", issues)
	if in.Budget != nil {
		if in.Budget.LimitUSD != nil && *in.Budget.LimitUSD < 0 {
			*issues = append(*issues, issue("budget.limit_usd", "must be >= 0"))
		}
	}
	if in.InitialManifest != nil {
		if in.InitialManifest.UsedTokens < 0 {
			*issues = append(*issues, issue("initial_manifest.used_tokens", "must be >= 0"))
		}
		validateManifestEntries(in.InitialManifest.Entries, 2000, "initial_manifest.entries", issues)
	}
}

func validateSessionPatch(in domain.SessionPatchInput, issues *[]validationIssue) {
	if in.PoolIDs != nil {
		if len(*in.PoolIDs) == 0 {
			*issues = append(*issues, issue("pool_ids", "at least one pool_id is required"))
		}
		if len(*in.PoolIDs) > 50 {
			*issues = append(*issues, issue("pool_ids", "at most 50 pool_ids are allowed"))
		}
	}
	if in.ACLSubjects != nil && len(*in.ACLSubjects) > 100 {
		*issues = append(*issues, issue("acl_subjects", "at most 100 acl_subjects are allowed"))
	}
	validateFrame(in.Frame, "frame", issues)
	if in.Budget != nil && in.Budget.LimitUSD != nil && *in.Budget.LimitUSD < 0 {
		*issues = append(*issues, issue("budget.limit_usd", "must be >= 0"))
	}
}

func validateGetContext(in domain.GetContextInput, issues *[]validationIssue) {
	if in.ArtifactID == "" && in.Ref == "" {
		*issues = append(*issues, issue("", "artifact_id or ref is required"))
	}
	mode := in.Mode
	if mode == "" {
		mode = "full"
	}
	switch mode {
	case "full", "excerpt", "diff":
	default:
		*issues = append(*issues, issue("mode", "mode must be full, excerpt, or diff"))
	}
	if mode == "diff" && in.SinceVersion == "" {
		*issues = append(*issues, issue("since_version", "since_version is required when mode=diff"))
	}
	if in.MaxTokens != nil && (*in.MaxTokens < 1 || *in.MaxTokens > 32000) {
		*issues = append(*issues, issue("max_tokens", "max_tokens must be between 1 and 32000"))
	}
	if len([]rune(in.Focus)) > 500 {
		*issues = append(*issues, issue("focus", "focus is too long"))
	}
}

func validateContextEvents(in domain.ContextEventsInput, issues *[]validationIssue) {
	if len(in.Events) < 1 || len(in.Events) > 100 {
		*issues = append(*issues, issue("events", "events must contain 1..100 items"))
	}
	for i, e := range in.Events {
		p := "events[" + itoa(i) + "]"
		switch e.Type {
		case "artifacts_seen":
			if len(e.Artifacts) < 1 || len(e.Artifacts) > 200 {
				*issues = append(*issues, issue(p+".artifacts", "artifacts must contain 1..200 items"))
			}
			for j, item := range e.Artifacts {
				ip := p + ".artifacts[" + itoa(j) + "]"
				if item.ArtifactID == "" {
					*issues = append(*issues, issue(ip+".artifact_id", "artifact_id is required"))
				}
				if item.Version == "" {
					*issues = append(*issues, issue(ip+".version", "version is required"))
				}
				if item.Tokens != nil && *item.Tokens < 0 {
					*issues = append(*issues, issue(ip+".tokens", "tokens must be >= 0"))
				}
				if item.Position != nil {
					switch *item.Position {
					case "prefix", "history", "tail", "unknown":
					default:
						*issues = append(*issues, issue(ip+".position", "invalid position"))
					}
				}
				if item.CacheState != nil {
					switch *item.CacheState {
					case "hot", "warm", "cold", "unknown":
					default:
						*issues = append(*issues, issue(ip+".cache_state", "invalid cache state"))
					}
				}
			}
		case "artifact_evicted":
			if len(e.ArtifactIDs) < 1 || len(e.ArtifactIDs) > 200 {
				*issues = append(*issues, issue(p+".artifact_ids", "artifact_ids must contain 1..200 items"))
			}
		case "usage":
			if e.Usage == nil {
				*issues = append(*issues, issue(p+".usage", "usage is required"))
			} else {
				validateUsage(*e.Usage, p+".usage", issues)
			}
		case "compaction":
			if e.RetainedArtifactIDs != nil && len(*e.RetainedArtifactIDs) > 2000 {
				*issues = append(*issues, issue(p+".retained_artifact_ids", "too many retained artifact ids"))
			}
		case "reset":
		default:
			*issues = append(*issues, issue(p+".type", "invalid event type"))
		}
	}
}

// ---------- Session routes ----------

func (a *App) registerSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/sessions", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.SessionCreateInput
		fields, err := decodeStrict(r, &in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateSessionCreate(in, fields, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.CreateSession(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusCreated, out)
	}))

	mux.HandleFunc("GET /v1/sessions/{sessionId}", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetSession(r.Context(), auth, r.PathValue("sessionId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("PATCH /v1/sessions/{sessionId}", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		rev, err := parseIfMatch(r)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var in domain.SessionPatchInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateSessionPatch(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		view, err := a.Svc.UpdateSession(r.Context(), auth, r.PathValue("sessionId"), in, rev)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("POST /v1/sessions/{sessionId}/close", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.SessionCloseInput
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
		view, err := a.Svc.CloseSession(r.Context(), auth, r.PathValue("sessionId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	// Runtime: next task / peek / manifest / context events / context.
	mux.HandleFunc("POST /v1/sessions/{sessionId}/next-task", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.NextTaskInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if in.WaitSeconds != nil && (*in.WaitSeconds < 0 || *in.WaitSeconds > 25) {
			issues = append(issues, issue("wait_seconds", "wait_seconds must be between 0 and 25"))
		}
		if in.PoolIDs != nil && (len(in.PoolIDs) == 0 || len(in.PoolIDs) > 50) {
			issues = append(issues, issue("pool_ids", "pool_ids must contain 1..50 items"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		reqID, err := requestIDFrom(r, in.RequestID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.NextTask(r.Context(), auth, r.PathValue("sessionId"), in, reqID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))

	mux.HandleFunc("POST /v1/sessions/{sessionId}/peek-next", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.PeekNextInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if in.MaxCandidates != nil && (*in.MaxCandidates < 1 || *in.MaxCandidates > 5) {
			issues = append(issues, issue("max_candidates", "max_candidates must be between 1 and 5"))
		}
		if in.PoolIDs != nil && len(in.PoolIDs) == 0 {
			issues = append(issues, issue("pool_ids", "pool_ids must not be empty"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		status, body, err := a.Svc.PeekNext(r.Context(), auth, r.PathValue("sessionId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, status, body)
	}))

	mux.HandleFunc("GET /v1/sessions/{sessionId}/prefetch", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		limit, err := queryLimitInRange(r, 3, 10)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.PrefetchSession(r.Context(), auth, r.PathValue("sessionId"), limit)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("GET /v1/sessions/{sessionId}/context-manifest", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		view, err := a.Svc.GetManifest(r.Context(), auth, r.PathValue("sessionId"))
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, view)
	}))

	mux.HandleFunc("PUT /v1/sessions/{sessionId}/context-manifest", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.ManifestPutInput
		fields, err := decodeStrict(r, &in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if !hasField(fields, "base_revision") {
			issues = append(issues, issue("base_revision", "base_revision is required"))
		}
		if in.BaseRevision < 0 {
			issues = append(issues, issue("base_revision", "base_revision must be >= 0"))
		}
		if in.Source != nil {
			switch *in.Source {
			case "gateway", "hooks", "sdk", "snapshot", "tools", "self_report":
			default:
				issues = append(issues, issue("source", "invalid manifest source"))
			}
		}
		if in.UsedTokens < 0 {
			issues = append(issues, issue("used_tokens", "used_tokens must be >= 0"))
		}
		if in.ObservedAt != nil && *in.ObservedAt != "" {
			parseTimestampField(*in.ObservedAt, "observed_at", &issues)
		}
		validateManifestEntries(in.Entries, 2000, "entries", &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.PutManifest(r.Context(), auth, r.PathValue("sessionId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST /v1/sessions/{sessionId}/context-events", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.ContextEventsInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateContextEvents(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.ApplyContextEvents(r.Context(), auth, r.PathValue("sessionId"), in, "")
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST /v1/sessions/{sessionId}/context", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.GetContextInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		validateGetContext(in, &issues)
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.GetContext(r.Context(), auth, r.PathValue("sessionId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
