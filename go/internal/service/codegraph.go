package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/codegraph"
	"github.com/context-broker/context-broker/internal/domain"
)

type codeEdgeView struct {
	FromRef    string          `json:"from_ref"`
	ToRef      string          `json:"to_ref"`
	Kind       string          `json:"kind"`
	Weight     float64         `json:"weight"`
	Confidence float64         `json:"confidence"`
	Evidence   json.RawMessage `json:"evidence"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

func validCodeEdgeKind(kind string) bool {
	for _, k := range codegraph.EdgeKinds {
		if kind == k {
			return true
		}
	}
	return false
}

// RebuildCodeGraph scans a local checkout and replaces auto-derived edges
// (imports/test_of/co_change) for repo_ref. External/manual edges of kinds
// symbol/reference/related are preserved.
func (s *Service) RebuildCodeGraph(ctx context.Context, workspaceID, root, repoRef string, includeGit bool, maxCommits int) (map[string]any, error) {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(repoRef) == "" {
		return nil, apperr.Validation("root and repo_ref are required", nil)
	}
	if maxCommits == 0 {
		maxCommits = 200
	}
	if maxCommits < 1 || maxCommits > 1000 {
		return nil, apperr.Validation("max_commits must be between 1 and 1000", nil)
	}
	graph, err := codegraph.Build(codegraph.Options{Root: root, RepoRef: repoRef, IncludeGit: includeGit, MaxCommits: maxCommits})
	if err != nil {
		return nil, apperr.Validation("code graph build failed: "+err.Error(), nil)
	}
	err = s.WithTx(ctx, func(tx pgx.Tx) error {
		// Built-in edges (heuristics + tree-sitter) are replaced for this
		// repo_ref; externally upserted symbol/reference/related edges are kept.
		if _, err := tx.Exec(ctx, `DELETE FROM code_edges
			WHERE workspace_id=$1
			  AND (left(from_ref, length($2))=$2 OR left(to_ref, length($2))=$2)
			  AND (kind IN ('imports','test_of','co_change') OR evidence->>'tool' = 'tree-sitter')`,
			workspaceID, graph.RepoRef); err != nil {
			return err
		}
		for _, e := range graph.Edges {
			var err error
			if codeEdgeTool(e) == "tree-sitter" {
				// Never overwrite an external (LSP/SCIP/manual) edge that has
				// the same from/to/kind pair.
				err = insertCodeEdgeIfAbsent(ctx, tx, workspaceID, e)
			} else {
				err = upsertCodeEdge(ctx, tx, workspaceID, e)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"repo_ref":        graph.RepoRef,
		"files":           graph.Stats.Files,
		"edges":           len(graph.Edges),
		"imports":         graph.Stats.Imports,
		"test_links":      graph.Stats.TestLinks,
		"co_change_edges": graph.Stats.CoChangeEdges,
		"symbols":         graph.Stats.Symbols,
		"reference_edges": graph.Stats.ReferenceEdges,
		"tree_sitter":     graph.Stats.TreeSitter,
		"git_used":        graph.Stats.GitUsed,
		"skipped_files":   graph.Stats.SkippedFiles,
	}, nil
}

func codeEdgeTool(e codegraph.Edge) string {
	if e.Evidence == nil {
		return ""
	}
	if tool, ok := e.Evidence["tool"].(string); ok {
		return tool
	}
	return ""
}

func insertCodeEdgeIfAbsent(ctx context.Context, q DBTX, workspaceID string, e codegraph.Edge) error {
	evidence := e.Evidence
	if evidence == nil {
		evidence = map[string]any{}
	}
	_, err := q.Exec(ctx, `INSERT INTO code_edges
		(workspace_id, from_ref, to_ref, kind, weight, confidence, evidence, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,now())
		ON CONFLICT (workspace_id, from_ref, to_ref, kind) DO NOTHING`,
		workspaceID, e.FromRef, e.ToRef, e.Kind, e.Weight, e.Confidence, string(mustJSON(evidence)))
	return err
}

func upsertCodeEdge(ctx context.Context, q DBTX, workspaceID string, e codegraph.Edge) error {
	evidence := e.Evidence
	if evidence == nil {
		evidence = map[string]any{}
	}
	_, err := q.Exec(ctx, `INSERT INTO code_edges
		(workspace_id, from_ref, to_ref, kind, weight, confidence, evidence, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,now())
		ON CONFLICT (workspace_id, from_ref, to_ref, kind) DO UPDATE SET
			weight = EXCLUDED.weight, confidence = EXCLUDED.confidence,
			evidence = EXCLUDED.evidence, updated_at = now()`,
		workspaceID, e.FromRef, e.ToRef, e.Kind, e.Weight, e.Confidence, string(mustJSON(evidence)))
	return err
}

// UpsertCodeEdges inserts or updates external edges (LSP/SCIP/other indexers or
// manual). Auto-derived edges from RebuildCodeGraph are replaced only for their
// own kinds/tool, so external edges survive rebuilds.
func (s *Service) UpsertCodeEdges(ctx context.Context, workspaceID string, in domain.CodeEdgeBatchInput) (int, error) {
	if len(in.Edges) < 1 || len(in.Edges) > 2000 {
		return 0, apperr.Validation("edges must contain 1..2000 items", nil)
	}
	prepared := make([]codegraph.Edge, 0, len(in.Edges))
	for i, raw := range in.Edges {
		prefix := "edges[" + itoaInt(i) + "]."
		from := strings.TrimSpace(raw.FromRef)
		to := strings.TrimSpace(raw.ToRef)
		if from == "" || len([]rune(from)) > 1000 {
			return 0, apperr.Validation("from_ref is required and must be at most 1000 chars", map[string]any{"path": prefix + "from_ref"})
		}
		if to == "" || len([]rune(to)) > 1000 {
			return 0, apperr.Validation("to_ref is required and must be at most 1000 chars", map[string]any{"path": prefix + "to_ref"})
		}
		if from == to {
			return 0, apperr.Validation("from_ref and to_ref must differ", map[string]any{"path": prefix + "to_ref"})
		}
		if !validCodeEdgeKind(raw.Kind) {
			return 0, apperr.Validation("invalid edge kind: "+raw.Kind, map[string]any{"path": prefix + "kind"})
		}
		weight := 1.0
		if raw.Weight != nil {
			weight = *raw.Weight
		}
		if weight <= 0 || weight > 10000 {
			return 0, apperr.Validation("weight must be in (0, 10000]", map[string]any{"path": prefix + "weight"})
		}
		confidence := 1.0
		if raw.Confidence != nil {
			confidence = *raw.Confidence
		}
		if confidence < 0 || confidence > 1 {
			return 0, apperr.Validation("confidence must be between 0 and 1", map[string]any{"path": prefix + "confidence"})
		}
		prepared = append(prepared, codegraph.Edge{
			FromRef: from, ToRef: to, Kind: raw.Kind, Weight: weight, Confidence: confidence, Evidence: raw.Evidence,
		})
	}
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		for _, e := range prepared {
			if err := upsertCodeEdge(ctx, tx, workspaceID, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(prepared), nil
}

// ListCodeEdges lists graph edges filtered by optional ref (either endpoint)
// and kind, plus per-kind counts for the workspace.
func (s *Service) ListCodeEdges(ctx context.Context, workspaceID, ref, kind string, limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	if kind != "" && !validCodeEdgeKind(kind) {
		return nil, apperr.Validation("invalid edge kind: "+kind, nil)
	}
	args := []any{workspaceID}
	clauses := []string{}
	if ref != "" {
		args = append(args, ref)
		clauses = append(clauses, "(from_ref=$"+itoaInt(len(args))+" OR to_ref=$"+itoaInt(len(args))+")")
	}
	if kind != "" {
		args = append(args, kind)
		clauses = append(clauses, "kind=$"+itoaInt(len(args)))
	}
	args = append(args, limit)
	where := ""
	if len(clauses) > 0 {
		where = " AND " + strings.Join(clauses, " AND ")
	}
	rows, err := s.DB.Query(ctx, `SELECT from_ref, to_ref, kind, weight::float8, confidence::float8, evidence, updated_at
		FROM code_edges WHERE workspace_id=$1`+where+`
		ORDER BY kind, from_ref, to_ref LIMIT $`+itoaInt(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []codeEdgeView{}
	for rows.Next() {
		var v codeEdgeView
		if err := rows.Scan(&v.FromRef, &v.ToRef, &v.Kind, &v.Weight, &v.Confidence, &v.Evidence, &v.UpdatedAt); err != nil {
			return nil, err
		}
		if len(v.Evidence) == 0 {
			v.Evidence = json.RawMessage(`{}`)
		}
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	countRows, err := s.DB.Query(ctx, `SELECT kind, COUNT(*) FROM code_edges WHERE workspace_id=$1 GROUP BY kind`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer countRows.Close()
	total := 0
	for countRows.Next() {
		var k string
		var n int
		if err := countRows.Scan(&k, &n); err != nil {
			return nil, err
		}
		counts[k] = n
		total += n
	}
	if err := countRows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{"items": items, "counts": counts, "total": total}, nil
}

type profileSettings struct {
	seedRefs      []string
	maxNeeds      int
	minConfidence float64
	maxDepth      int
}

func parseProfileSettings(in domain.TaskProfileInput) (profileSettings, error) {
	st := profileSettings{seedRefs: in.SeedRefs, maxNeeds: 8, minConfidence: 0.3, maxDepth: 2}
	if len(in.SeedRefs) > 200 {
		return st, apperr.Validation("seed_refs must contain at most 200 items", nil)
	}
	for _, ref := range in.SeedRefs {
		if len([]rune(ref)) > 1000 {
			return st, apperr.Validation("seed_refs items must be at most 1000 chars", nil)
		}
	}
	if in.MaxNeeds != nil {
		if *in.MaxNeeds < 1 || *in.MaxNeeds > 50 {
			return st, apperr.Validation("max_needs must be between 1 and 50", nil)
		}
		st.maxNeeds = *in.MaxNeeds
	}
	if in.MinConfidence != nil {
		if *in.MinConfidence < 0 || *in.MinConfidence > 1 {
			return st, apperr.Validation("min_confidence must be between 0 and 1", nil)
		}
		st.minConfidence = *in.MinConfidence
	}
	if in.MaxDepth != nil {
		if *in.MaxDepth < 1 || *in.MaxDepth > 3 {
			return st, apperr.Validation("max_depth must be between 1 and 3", nil)
		}
		st.maxDepth = *in.MaxDepth
	}
	return st, nil
}

// computeTaskProfile loads the workspace code graph and artifacts and derives
// context needs for a task.
func (s *Service) computeTaskProfile(ctx context.Context, q DBTX, workspaceID string, task *domain.TaskRow, st profileSettings) (codegraph.ProfileResult, error) {
	artifactRows, err := q.Query(ctx, `SELECT id, ref, current_version, size_tokens, trust FROM artifacts
		WHERE workspace_id=$1 ORDER BY ref LIMIT 5000`, workspaceID)
	if err != nil {
		return codegraph.ProfileResult{}, err
	}
	artifacts := []codegraph.ArtifactInfo{}
	for artifactRows.Next() {
		var a codegraph.ArtifactInfo
		if err := artifactRows.Scan(&a.ID, &a.Ref, &a.CurrentVersion, &a.SizeTokens, &a.Trust); err != nil {
			artifactRows.Close()
			return codegraph.ProfileResult{}, err
		}
		artifacts = append(artifacts, a)
	}
	err = artifactRows.Err()
	artifactRows.Close()
	if err != nil {
		return codegraph.ProfileResult{}, err
	}
	if len(artifacts) == 0 {
		return codegraph.ProfileResult{Needs: []domain.ContextNeed{}, Seeds: []string{}}, nil
	}

	edgeRows, err := q.Query(ctx, `SELECT from_ref, to_ref, kind, weight::float8, confidence::float8, evidence
		FROM code_edges WHERE workspace_id=$1 ORDER BY kind, from_ref, to_ref LIMIT 20000`, workspaceID)
	if err != nil {
		return codegraph.ProfileResult{}, err
	}
	edges := []codegraph.Edge{}
	for edgeRows.Next() {
		var e codegraph.Edge
		var evidence []byte
		if err := edgeRows.Scan(&e.FromRef, &e.ToRef, &e.Kind, &e.Weight, &e.Confidence, &evidence); err != nil {
			edgeRows.Close()
			return codegraph.ProfileResult{}, err
		}
		e.Evidence = nil
		edges = append(edges, e)
	}
	err = edgeRows.Err()
	edgeRows.Close()
	if err != nil {
		return codegraph.ProfileResult{}, err
	}

	text := task.Title + "\n" + task.Goal + "\n" + strings.Join(task.AcceptanceCriteria, "\n")
	return codegraph.Profile(artifacts, edges, codegraph.ProfileOptions{
		Text: text, WriteScope: task.WriteScope, SeedRefs: st.seedRefs,
		MaxNeeds: st.maxNeeds, MinConfidence: st.minConfidence, MaxDepth: st.maxDepth,
	}), nil
}

// ProfileTask derives context_needs for a task from the code graph. With
// apply=true (and a blocked/ready task) it stores the profile on the task and
// merges the derived write scope; otherwise it returns a preview.
func (s *Service) ProfileTask(ctx context.Context, workspaceID, taskID string, in domain.TaskProfileInput) (map[string]any, error) {
	st, err := parseProfileSettings(in)
	if err != nil {
		return nil, err
	}
	needsEmpty := []domain.ContextNeed{}
	seedsEmpty := []string{}

	if !in.Apply {
		task, err := getTask(ctx, s.DB, workspaceID, taskID, false)
		if err != nil {
			return nil, err
		}
		prof, err := s.computeTaskProfile(ctx, s.DB, workspaceID, task, st)
		if err != nil {
			return nil, err
		}
		views, err := s.taskViews(ctx, s.DB, []*domain.TaskRow{task})
		if err != nil {
			return nil, err
		}
		needs := prof.Needs
		if needs == nil {
			needs = needsEmpty
		}
		seeds := prof.Seeds
		if seeds == nil {
			seeds = seedsEmpty
		}
		return map[string]any{"task": &views[0], "context_needs": needs, "seeds": seeds, "applied": false}, nil
	}

	var out map[string]any
	err = s.WithTx(ctx, func(tx pgx.Tx) error {
		task, err := getTask(ctx, tx, workspaceID, taskID, true)
		if err != nil {
			return err
		}
		if task.Status != domain.StatusBlocked && task.Status != domain.StatusReady {
			return apperr.Conflict("TASK_LEASED", "Only blocked or ready tasks can be profiled", map[string]any{
				"task_id": taskID, "status": task.Status,
			})
		}
		prof, err := s.computeTaskProfile(ctx, tx, workspaceID, task, st)
		if err != nil {
			return err
		}
		applied := false
		updated := task
		if len(prof.Needs) > 0 {
			computedScope, err := s.computeWriteScope(ctx, tx, workspaceID, prof.Needs)
			if err != nil {
				return err
			}
			mergedScope := normalizeStringSlice(append(append([]string{}, task.WriteScope...), computedScope...))
			row := tx.QueryRow(ctx, `UPDATE tasks SET context_needs=$3, write_scope=$4, updated_at=now(), revision=revision+1
				WHERE workspace_id=$1 AND id=$2 RETURNING `+taskCols, workspaceID, taskID, prof.Needs, mergedScope)
			updated, err = scanTask(row)
			if err != nil {
				return err
			}
			applied = true
		}
		views, err := s.taskViews(ctx, tx, []*domain.TaskRow{updated})
		if err != nil {
			return err
		}
		needs := prof.Needs
		if needs == nil {
			needs = needsEmpty
		}
		seeds := prof.Seeds
		if seeds == nil {
			seeds = seedsEmpty
		}
		out = map[string]any{"task": &views[0], "context_needs": needs, "seeds": seeds, "applied": applied}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// autoProfileTask applies a code-graph profile to a newly created/updated task
// when auto_profile=true. It is a no-op (nil, nil) when the graph yields no
// needs.
func (s *Service) autoProfileTask(ctx context.Context, workspaceID, taskID string) (*domain.TaskView, error) {
	out, err := s.ProfileTask(ctx, workspaceID, taskID, domain.TaskProfileInput{Apply: true})
	if err != nil {
		return nil, err
	}
	applied, _ := out["applied"].(bool)
	if !applied {
		return nil, nil
	}
	view, _ := out["task"].(*domain.TaskView)
	return view, nil
}

func itoaInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
