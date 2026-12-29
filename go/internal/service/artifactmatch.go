package service

import (
	"context"
	"path"
	"strings"

	"github.com/context-broker/context-broker/internal/domain"
)

// normalizeArtifactCandidatePath cleans a file path extracted from an external
// system (for example an OpenSpec task). Artifact refs such as
// "repo://shop/src/foo.go" match candidates like "./src/foo.go" or
// "/work/src/foo.go" by path suffix in MatchArtifactPaths; full refs are kept
// as-is.
func normalizeArtifactCandidatePath(raw string) string {
	p := strings.TrimSpace(raw)
	p = strings.Trim(p, "`\"'")
	p = strings.ReplaceAll(p, "\\", "/")
	if p == "" {
		return ""
	}
	if strings.Contains(p, "://") {
		return p
	}
	p = strings.TrimPrefix(p, "./")
	// Absolute paths may include a machine-specific checkout prefix; match by
	// their longest suffix against registered artifact refs.
	p = strings.TrimLeft(p, "/")
	p = path.Clean(p)
	if p == "." || p == "" || p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

// MatchArtifactPaths maps extracted local file paths to registered artifacts in
// the workspace: exact ref match or artifact ref suffix "/<path>". It is used
// by filesystem-based adapters (OpenSpec) so tasks can automatically carry
// context_needs/write_scope and benefit from context-aware routing.
func (s *Service) MatchArtifactPaths(ctx context.Context, workspaceID string, paths []string) (map[string]domain.ArtifactLite, error) {
	out := map[string]domain.ArtifactLite{}
	if len(paths) == 0 {
		return out, nil
	}
	rows, err := s.DB.Query(ctx, `SELECT id, ref, current_version, size_tokens, trust FROM artifacts
		WHERE workspace_id=$1 ORDER BY ref LIMIT 5000`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	artifacts := []domain.ArtifactLite{}
	for rows.Next() {
		var a domain.ArtifactLite
		if err := rows.Scan(&a.ID, &a.Ref, &a.CurrentVersion, &a.SizeTokens, &a.Trust); err != nil {
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, raw := range paths {
		cand := normalizeArtifactCandidatePath(raw)
		if cand == "" {
			continue
		}
		var best *domain.ArtifactLite
		for i := range artifacts {
			ref := artifacts[i].Ref
			if ref != cand && !strings.HasSuffix(ref, "/"+cand) {
				continue
			}
			if best == nil || len(ref) < len(best.Ref) {
				a := artifacts[i]
				best = &a
			}
		}
		if best != nil {
			out[raw] = *best
		}
	}
	return out, nil
}
