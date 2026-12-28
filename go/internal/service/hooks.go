package service

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

// ProcessHooks implements the V1 hooks/gateway telemetry adapter.
//
// Harnesses and gateways send normalized hook events (see domain.HookEvent).
// The adapter translates common tool-call hooks into manifest/usage updates:
//
//   - read-like tools (Read, read_file, grep, ...) -> artifacts_seen;
//   - write/edit-like tools (Edit, Write, MultiEdit, apply_patch, ...) ->
//     artifact_written (manifest entry becomes unknown/cold);
//   - compaction/pre_compact -> compaction (optionally keeping retained ids);
//   - reset/context_reset -> reset;
//   - usage/stop/gateway_response with usage -> usage event;
//   - explicit artifact_id/artifact_ref/file_path can override tool heuristics.
//
// File paths are translated to artifact refs with repo_root + repo_ref (for
// example /workspace/shop/foo.go + /workspace/shop + repo://shop/ leaves
// repo://shop/foo.go).
//
// Trusted sources (gateway/hooks/sdk) are accepted only from admin or ingest
// tokens. A session token calling the adapter is downgraded to self_report,
// with the lower cache-confidence weight used by context events.
func (s *Service) ProcessHooks(ctx context.Context, auth *Auth, sessionID string, in domain.HookBatchInput) (map[string]any, error) {
	if err := AssertTelemetryAccess(auth, sessionID); err != nil {
		return nil, err
	}
	source := strings.ToLower(strings.TrimSpace(in.Source))
	if source == "" {
		source = "hooks"
	}
	switch source {
	case "hooks", "gateway", "sdk", "self_report":
	default:
		return nil, apperr.Validation("invalid telemetry source: "+source, map[string]any{"path": "source"})
	}
	effectiveSource := source
	if !auth.IsTrustedTelemetry() {
		// Session tokens may use the adapter for convenience, but their events
		// are never treated as trusted gateway/hooks telemetry.
		effectiveSource = "self_report"
	}
	if len(in.Events) < 1 || len(in.Events) > 200 {
		return nil, apperr.Validation("events must contain 1..200 items", map[string]any{"path": "events"})
	}
	if len([]rune(in.RepoRef)) > 500 {
		return nil, apperr.Validation("repo_ref is too long", map[string]any{"path": "repo_ref"})
	}
	if len([]rune(in.RepoRoot)) > 500 {
		return nil, apperr.Validation("repo_root is too long", map[string]any{"path": "repo_root"})
	}

	mapped := map[string]int{
		"artifacts_seen": 0, "artifacts_written": 0, "artifacts_evicted": 0,
		"usage": 0, "compaction": 0, "reset": 0,
	}
	ignored, unmatched := 0, 0
	var events []domain.ContextEventInput

	// artifactEvent resolves h to a known artifact and appends the mapped
	// context event. Missing location metadata counts as ignored; a location
	// that does not resolve to an artifact counts as unmatched.
	artifactEvent := func(action string, h domain.HookEvent) error {
		art, hadLocation, err := s.resolveHookArtifact(ctx, s.DB, auth.WorkspaceID, in.RepoRef, in.RepoRoot, h)
		if err != nil {
			return err
		}
		if art == nil {
			if hadLocation {
				unmatched++
			} else {
				ignored++
			}
			return nil
		}
		switch action {
		case "seen":
			version := art.CurrentVersion
			tokens := art.SizeTokens
			if h.Tokens != nil {
				tokens = *h.Tokens
			}
			cache := "warm"
			if h.CacheState != nil && *h.CacheState != "" {
				cache = *h.CacheState
			}
			position := "history"
			if h.Position != nil && *h.Position != "" {
				position = *h.Position
			}
			events = append(events, domain.ContextEventInput{
				Type: "artifacts_seen",
				Artifacts: []domain.ArtifactSeenInput{{
					ArtifactID: art.ID, Version: version, Tokens: &tokens, Position: &position, CacheState: &cache,
				}},
			})
			mapped["artifacts_seen"]++
		case "written":
			events = append(events, domain.ContextEventInput{
				Type:      "artifact_written",
				Artifacts: []domain.ArtifactSeenInput{{ArtifactID: art.ID, Version: art.CurrentVersion}},
			})
			mapped["artifacts_written"]++
		case "evicted":
			events = append(events, domain.ContextEventInput{Type: "artifact_evicted", ArtifactIDs: []string{art.ID}})
			mapped["artifacts_evicted"]++
		}
		return nil
	}

	for _, h := range in.Events {
		key := normalizeHookKey(h.Hook)
		action := explicitHookAction(h.Action)
		switch key {
		case "posttooluse", "tooluse", "toolresult":
			if action == "" {
				action = toolAction(h.Tool)
			}
			if action == "" {
				ignored++
				continue
			}
			if err := artifactEvent(action, h); err != nil {
				return nil, err
			}
		case "artifactwritten", "filewritten":
			if err := artifactEvent("written", h); err != nil {
				return nil, err
			}
		case "artifactevicted", "fileevicted":
			if err := artifactEvent("evicted", h); err != nil {
				return nil, err
			}
		case "artifactsseen", "fileread":
			if action == "" {
				action = "seen"
			}
			if err := artifactEvent(action, h); err != nil {
				return nil, err
			}
		case "precompact", "compaction":
			events = append(events, domain.ContextEventInput{Type: "compaction", RetainedArtifactIDs: h.RetainedArtifactIDs})
			mapped["compaction"]++
		case "reset", "contextreset":
			events = append(events, domain.ContextEventInput{Type: "reset"})
			mapped["reset"]++
		case "usage", "stop", "subagentstop", "sessionend", "gatewayresponse":
			if h.Usage == nil {
				ignored++
				continue
			}
			events = append(events, domain.ContextEventInput{Type: "usage", LeaseID: h.LeaseID, Usage: h.Usage})
			mapped["usage"]++
		default:
			// PreToolUse and unknown harness hooks are intentionally no-ops:
			// marking a read before it happens would claim context the model
			// may never have received.
			ignored++
		}
	}

	response := map[string]any{
		"accepted":       len(in.Events),
		"applied_events": len(events),
		"ignored":        ignored,
		"unmatched":      unmatched,
		"source":         effectiveSource,
		"mapped": map[string]any{
			"artifacts_seen": mapped["artifacts_seen"], "artifacts_written": mapped["artifacts_written"],
			"artifacts_evicted": mapped["artifacts_evicted"], "usage": mapped["usage"],
			"compaction": mapped["compaction"], "reset": mapped["reset"],
		},
	}
	if len(events) == 0 {
		// Nothing to apply: do not bump manifest_revision for ignored hooks.
		session, err := getSession(ctx, s.DB, auth.WorkspaceID, sessionID, false)
		if err != nil {
			return nil, err
		}
		spent, err := getSessionSpent(ctx, s.DB, auth.WorkspaceID, sessionID)
		if err != nil {
			return nil, err
		}
		response["manifest_revision"] = session.ManifestRevision
		response["estimated_cost_usd"] = 0.0
		response["budget_spent_usd"] = domain.RoundUSD(spent)
		return response, nil
	}
	applied, err := s.ApplyContextEvents(ctx, auth, sessionID, domain.ContextEventsInput{Events: events}, effectiveSource)
	if err != nil {
		return nil, err
	}
	response["manifest_revision"] = applied["manifest_revision"]
	response["estimated_cost_usd"] = applied["estimated_cost_usd"]
	response["budget_spent_usd"] = applied["budget_spent_usd"]
	return response, nil
}

// resolveHookArtifact resolves an explicit artifact_id/artifact_ref or derives
// an artifact ref from file_path. It returns hadLocation=true when the hook
// named an artifact or file path that simply did not match any artifact.
func (s *Service) resolveHookArtifact(ctx context.Context, q DBTX, workspaceID, repoRef, repoRoot string, h domain.HookEvent) (*domain.ArtifactRow, bool, error) {
	if id := strings.TrimSpace(h.ArtifactID); id != "" {
		a, err := scanArtifact(q.QueryRow(ctx, "SELECT "+artifactCols+" FROM artifacts WHERE workspace_id=$1 AND id=$2", workspaceID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, true, nil
		}
		if err != nil {
			return nil, true, err
		}
		return a, true, nil
	}
	ref := strings.TrimSpace(h.ArtifactRef)
	hadLocation := ref != "" || strings.TrimSpace(h.FilePath) != ""
	if ref == "" {
		ref = deriveArtifactRef(h.FilePath, repoRoot, repoRef)
	}
	if ref == "" {
		return nil, hadLocation, nil
	}
	a, err := scanArtifact(q.QueryRow(ctx, "SELECT "+artifactCols+" FROM artifacts WHERE workspace_id=$1 AND ref=$2", workspaceID, ref))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, hadLocation, nil
	}
	if err != nil {
		return nil, hadLocation, err
	}
	return a, hadLocation, nil
}

// deriveArtifactRef maps a tool file path to an artifact ref using repo_root
// (filesystem root of the checkout) and repo_ref (ref prefix such as
// repo://shop/). Paths already starting with repo_ref are returned unchanged.
func deriveArtifactRef(filePath, repoRoot, repoRef string) string {
	fp := strings.ReplaceAll(strings.TrimSpace(filePath), "\\", "/")
	if fp == "" {
		return ""
	}
	ref := strings.TrimSpace(repoRef)
	if ref != "" && strings.HasPrefix(fp, ref) {
		return fp
	}
	root := strings.TrimSuffix(strings.ReplaceAll(strings.TrimSpace(repoRoot), "\\", "/"), "/")
	if root != "" {
		if fp == root {
			return ""
		}
		if strings.HasPrefix(fp, root+"/") {
			fp = strings.TrimPrefix(fp, root+"/")
		} else if strings.HasPrefix(fp, "/") {
			// An absolute path outside the configured checkout does not belong
			// to this repo_ref and must not be mapped into it.
			return ""
		}
	}
	if ref == "" {
		return ""
	}
	if !strings.HasSuffix(ref, "/") {
		ref += "/"
	}
	rel := strings.TrimPrefix(path.Clean("/"+fp), "/")
	if rel == "" || rel == "." {
		return ""
	}
	return ref + rel
}

// normalizeHookKey lowercases and removes separators so Claude Code style
// names (PostToolUse, PreCompact) and snake_case names (post_tool_use,
// pre_compact) compare equal.
func normalizeHookKey(hook string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(hook)) {
		if r == '_' || r == '-' || r == ' ' || r == '.' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func explicitHookAction(action string) string {
	switch normalizeHookKey(action) {
	case "seen", "read":
		return "seen"
	case "written", "write", "edit", "edited", "modified":
		return "written"
	case "evicted", "evict":
		return "evicted"
	}
	return ""
}

// toolAction classifies a tool name into the manifest effect of running it.
// Write/edit tools win over read heuristics (MultiEdit is a write tool), and
// unknown tools (Bash, tests, web search) have no artifact effect.
func toolAction(tool string) string {
	key := normalizeHookKey(tool)
	if key == "" {
		return ""
	}
	for _, marker := range []string{"edit", "write", "applypatch", "createfile", "deletefile", "removefile", "rename", "movefile"} {
		if strings.Contains(key, marker) {
			return "written"
		}
	}
	for _, marker := range []string{"read", "view", "cat", "grep", "glob", "open", "fetch", "search"} {
		if strings.Contains(key, marker) {
			return "seen"
		}
	}
	return ""
}
