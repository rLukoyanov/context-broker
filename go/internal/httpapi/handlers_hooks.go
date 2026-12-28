package httpapi

import (
	"net/http"

	"github.com/context-broker/context-broker/internal/domain"
)

// registerHookRoutes mounts the V1 hooks/gateway telemetry adapter:
//
//	POST /v1/adapters/hooks/{sessionId}
//
// Admin and ingest tokens may send events for any session; a session token may
// only target its own session (and is downgraded to self_report by the
// service). The endpoint maps harness hook events (PostToolUse / post_tool_use,
// PreCompact, Stop, usage, ...) to manifest/usage updates.
func (a *App) registerHookRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/adapters/hooks/{sessionId}", a.withAuth(false, false, func(w http.ResponseWriter, r *http.Request, auth *serviceAuthT) {
		var in domain.HookBatchInput
		if _, err := decodeStrict(r, &in); err != nil {
			a.writeError(w, r, err)
			return
		}
		var issues []validationIssue
		if in.Source != "" {
			switch in.Source {
			case "hooks", "gateway", "sdk", "self_report":
			default:
				issues = append(issues, issue("source", "source must be hooks, gateway, sdk, or self_report"))
			}
		}
		if len([]rune(in.RepoRef)) > 500 {
			issues = append(issues, issue("repo_ref", "repo_ref is too long"))
		}
		if len([]rune(in.RepoRoot)) > 500 {
			issues = append(issues, issue("repo_root", "repo_root is too long"))
		}
		if len(in.Events) < 1 || len(in.Events) > 200 {
			issues = append(issues, issue("events", "events must contain 1..200 items"))
		}
		for i, ev := range in.Events {
			p := "events[" + itoa(i) + "]"
			if !validLen(ev.Hook, 1, 100) {
				issues = append(issues, issue(p+".hook", "hook is required and must be 1..100 chars"))
			}
			if len([]rune(ev.Tool)) > 100 {
				issues = append(issues, issue(p+".tool", "tool is too long"))
			}
			if len([]rune(ev.FilePath)) > 2000 {
				issues = append(issues, issue(p+".file_path", "file_path is too long"))
			}
			if len([]rune(ev.ArtifactID)) > 1000 {
				issues = append(issues, issue(p+".artifact_id", "artifact_id is too long"))
			}
			if len([]rune(ev.ArtifactRef)) > 1000 {
				issues = append(issues, issue(p+".artifact_ref", "artifact_ref is too long"))
			}
			if ev.Action != "" {
				switch ev.Action {
				case "seen", "read", "written", "write", "edit", "edited", "modified", "evicted", "evict":
				default:
					issues = append(issues, issue(p+".action", "action must be seen, read, written, write, edit, or evicted"))
				}
			}
			if ev.Tokens != nil && *ev.Tokens < 0 {
				issues = append(issues, issue(p+".tokens", "tokens must be >= 0"))
			}
			if ev.CacheState != nil {
				switch *ev.CacheState {
				case "hot", "warm", "cold", "unknown":
				default:
					issues = append(issues, issue(p+".cache_state", "invalid cache state"))
				}
			}
			if ev.Position != nil {
				switch *ev.Position {
				case "prefix", "history", "tail", "unknown":
				default:
					issues = append(issues, issue(p+".position", "invalid position"))
				}
			}
			if ev.Usage != nil {
				validateUsage(*ev.Usage, p+".usage", &issues)
			}
			if ev.LeaseID != nil && len([]rune(*ev.LeaseID)) > 200 {
				issues = append(issues, issue(p+".lease_id", "lease_id is too long"))
			}
			if ev.RetainedArtifactIDs != nil {
				if len(*ev.RetainedArtifactIDs) > 2000 {
					issues = append(issues, issue(p+".retained_artifact_ids", "too many retained artifact ids"))
				}
				for _, id := range *ev.RetainedArtifactIDs {
					if id == "" {
						issues = append(issues, issue(p+".retained_artifact_ids", "retained artifact ids must be non-empty"))
						break
					}
				}
			}
		}
		if err := ensureNoIssues(issues); err != nil {
			a.writeError(w, r, err)
			return
		}
		out, err := a.Svc.ProcessHooks(r.Context(), auth, r.PathValue("sessionId"), in)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		a.writeJSON(w, http.StatusOK, out)
	}))
}
