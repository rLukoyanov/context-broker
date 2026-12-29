package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/context-broker/context-broker/internal/codegraph"
	"github.com/context-broker/context-broker/internal/domain"
)

func validCodeEdgeKind(kind string) bool {
	for _, k := range codegraph.EdgeKinds {
		if kind == k {
			return true
		}
	}
	return false
}

func queryLimitInRange(r *http.Request, fallback, max int) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max {
		return 0, validationFailed([]validationIssue{issue("limit", "limit must be between 1 and "+itoa(max))})
	}
	return n, nil
}

// registerCodeGraphRoutes exposes the V1 code-graph/auto-profile endpoints
// (admin only):
//
//	POST /v1/code-graph/build       scan a local checkout -> imports/test_of/co_change/tree-sitter reference edges
//	POST /v1/code-graph/edges       upsert external edges (LSP/SCIP/manual)
//	GET  /v1/code-graph/edges       inspect edges and per-kind counts
//	POST /v1/tasks/{taskId}/profile derive context_needs from the graph (preview or apply)
func (a *App) registerCodeGraphRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/code-graph/build", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.CodeGraphBuildInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if !validLen(in.Root, 1, 2000) {
			issues = append(issues, issue("root", "root is required and must be at most 2000 chars"))
		}
		if !validLen(in.RepoRef, 1, 1000) {
			issues = append(issues, issue("repo_ref", "repo_ref is required and must be at most 1000 chars"))
		}
		if in.MaxCommits != nil && (*in.MaxCommits < 1 || *in.MaxCommits > 1000) {
			issues = append(issues, issue("max_commits", "max_commits must be between 1 and 1000"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		includeGit := true
		if in.IncludeGit != nil {
			includeGit = *in.IncludeGit
		}
		maxCommits := 200
		if in.MaxCommits != nil {
			maxCommits = *in.MaxCommits
		}
		out, err := a.Svc.RebuildCodeGraph(r.Context(), auth.WorkspaceID, strings.TrimSpace(in.Root), strings.TrimSpace(in.RepoRef), includeGit, maxCommits)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST /v1/code-graph/edges", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.CodeEdgeBatchInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if len(in.Edges) < 1 || len(in.Edges) > 2000 {
			issues = append(issues, issue("edges", "edges must contain 1..2000 items"))
		}
		for i, e := range in.Edges {
			p := "edges[" + itoa(i) + "]"
			if !validLen(e.FromRef, 1, 1000) {
				issues = append(issues, issue(p+".from_ref", "from_ref is required and must be at most 1000 chars"))
			}
			if !validLen(e.ToRef, 1, 1000) {
				issues = append(issues, issue(p+".to_ref", "to_ref is required and must be at most 1000 chars"))
			}
			if e.FromRef != "" && e.FromRef == e.ToRef {
				issues = append(issues, issue(p+".to_ref", "from_ref and to_ref must differ"))
			}
			if !validCodeEdgeKind(e.Kind) {
				issues = append(issues, issue(p+".kind", "kind must be imports, test_of, co_change, symbol, reference, or related"))
			}
			if e.Weight != nil && (*e.Weight <= 0 || *e.Weight > 10000) {
				issues = append(issues, issue(p+".weight", "weight must be in (0, 10000]"))
			}
			if e.Confidence != nil && (*e.Confidence < 0 || *e.Confidence > 1) {
				issues = append(issues, issue(p+".confidence", "confidence must be between 0 and 1"))
			}
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		n, err := a.Svc.UpsertCodeEdges(r.Context(), auth.WorkspaceID, in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, map[string]any{"upserted": n})
	}))

	mux.HandleFunc("GET /v1/code-graph/edges", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		limit, err := queryLimitInRange(r, 200, 1000)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		kind := r.URL.Query().Get("kind")
		if kind != "" && !validCodeEdgeKind(kind) {
			a.writeError(w, r, validationFailed([]validationIssue{issue("kind", "invalid edge kind")}))
			return
		}
		out, err := a.Svc.ListCodeEdges(r.Context(), auth.WorkspaceID, r.URL.Query().Get("ref"), kind, limit)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))

	mux.HandleFunc("POST /v1/tasks/{taskId}/profile", a.withAuth(true, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.TaskProfileInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if len(in.SeedRefs) > 200 {
			issues = append(issues, issue("seed_refs", "seed_refs must contain at most 200 items"))
		}
		for i, ref := range in.SeedRefs {
			if !validLen(ref, 1, 1000) {
				issues = append(issues, issue("seed_refs["+itoa(i)+"]", "seed ref must be 1..1000 chars"))
			}
		}
		if in.MaxNeeds != nil && (*in.MaxNeeds < 1 || *in.MaxNeeds > 50) {
			issues = append(issues, issue("max_needs", "max_needs must be between 1 and 50"))
		}
		if in.MinConfidence != nil && (*in.MinConfidence < 0 || *in.MinConfidence > 1) {
			issues = append(issues, issue("min_confidence", "min_confidence must be between 0 and 1"))
		}
		if in.MaxDepth != nil && (*in.MaxDepth < 1 || *in.MaxDepth > 3) {
			issues = append(issues, issue("max_depth", "max_depth must be between 1 and 3"))
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.ProfileTask(r.Context(), auth.WorkspaceID, r.PathValue("taskId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
