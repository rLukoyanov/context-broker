package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func hasACLAccess(acl, subjects []string) bool {
	if len(acl) == 0 || len(subjects) == 0 {
		return false
	}
	set := make(map[string]bool, len(subjects))
	for _, s := range subjects {
		set[s] = true
	}
	for _, entry := range acl {
		if set[entry] {
			return true
		}
	}
	return false
}

func sliceRunes(s string, start, end int) string {
	r := []rune(s)
	if start < 0 {
		start = 0
	}
	if end > len(r) {
		end = len(r)
	}
	if start >= end {
		return ""
	}
	return string(r[start:end])
}

func truncateText(text string, maxChars int) (string, bool) {
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text, false
	}
	cut := maxChars
	if cut < 0 {
		cut = 0
	}
	if cut > len(runes) {
		cut = len(runes)
	}
	return string(runes[:cut]) + "\n...[truncated]", true
}

// unifiedDiffLines builds a compact line-based unified diff with `context`
// unchanged lines around each change. It is intentionally dependency-free and
// only needs to be readable by agents, not byte-compatible with any specific
// diff implementation.
func unifiedDiffLines(ref, oldText, newText, oldVersion, newVersion string, contextLines int) string {
	oldLines := strings.Split(oldText, "\n")
	newLines := strings.Split(newText, "\n")
	n, m := len(oldLines), len(newLines)
	// LCS dynamic programming table.
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	type op struct {
		kind byte // ' ', '-', '+'
		text string
	}
	var ops []op
	i, j := 0, 0
	for i < n && j < m {
		if oldLines[i] == newLines[j] {
			ops = append(ops, op{' ', oldLines[i]})
			i++
			j++
		} else if lcs[i+1][j] >= lcs[i][j+1] {
			ops = append(ops, op{'-', oldLines[i]})
			i++
		} else {
			ops = append(ops, op{'+', newLines[j]})
			j++
		}
	}
	for i < n {
		ops = append(ops, op{'-', oldLines[i]})
		i++
	}
	for j < m {
		ops = append(ops, op{'+', newLines[j]})
		j++
	}
	// Keep only changed ops and their surrounding context.
	keep := make([]bool, len(ops))
	for idx, o := range ops {
		if o.kind == ' ' {
			continue
		}
		lo := idx - contextLines
		if lo < 0 {
			lo = 0
		}
		hi := idx + contextLines
		if hi >= len(ops) {
			hi = len(ops) - 1
		}
		for k := lo; k <= hi; k++ {
			keep[k] = true
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s (%s)\n+++ %s (%s)\n", ref, oldVersion, ref, newVersion)
	for idx, o := range ops {
		if !keep[idx] {
			continue
		}
		out.WriteByte(o.kind)
		out.WriteString(o.text)
		out.WriteByte('\n')
	}
	return out.String()
}

// GetContext resolves an artifact (by id or ref, respecting ACLs and the
// session's pinned version) and returns full content, a focused excerpt, or a
// unified diff, truncated to max_tokens*4 characters.
func (s *Service) GetContext(ctx context.Context, auth *Auth, sessionID string, in domain.GetContextInput) (map[string]any, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return nil, err
	}
	session, err := getSession(ctx, s.DB, auth.WorkspaceID, sessionID, false)
	if err != nil {
		return nil, err
	}
	var artifact *domain.ArtifactRow
	if in.ArtifactID != "" {
		artifact, err = scanArtifact(s.DB.QueryRow(ctx, "SELECT "+artifactCols+" FROM artifacts WHERE workspace_id=$1 AND id=$2", auth.WorkspaceID, in.ArtifactID))
	} else {
		artifact, err = scanArtifact(s.DB.QueryRow(ctx, "SELECT "+artifactCols+" FROM artifacts WHERE workspace_id=$1 AND ref=$2", auth.WorkspaceID, in.Ref))
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Artifact not found", map[string]any{"artifact_id": in.ArtifactID, "ref": in.Ref})
	}
	if err != nil {
		return nil, err
	}
	if !hasACLAccess(artifact.ACL, session.ACLSubjects) {
		return nil, apperr.NotFound("Artifact not found", map[string]any{"artifact_id": in.ArtifactID, "ref": in.Ref})
	}

	mode := in.Mode
	if mode == "" {
		mode = "full"
	}
	switch mode {
	case "full", "excerpt", "diff":
	default:
		return nil, apperr.Validation("invalid context mode: "+mode, nil)
	}
	if mode == "diff" && in.SinceVersion == "" {
		return nil, apperr.Unprocessable("VALIDATION_ERROR", "since_version is required for diff mode", nil)
	}
	maxTokens := 4000
	if in.MaxTokens != nil {
		maxTokens = *in.MaxTokens
	}
	if maxTokens < 1 {
		return nil, apperr.Validation("max_tokens must be >= 1", nil)
	}

	version := in.Version
	if version == "" {
		var pinned string
		err := s.DB.QueryRow(ctx, `SELECT pa->>'version'
			FROM leases l
			CROSS JOIN LATERAL jsonb_array_elements(l.pinned_artifacts) pa
			WHERE l.workspace_id=$1 AND l.session_id=$2
			  AND l.status IN ('active','submitted')
			  AND pa->>'artifact_id'=$3
			ORDER BY l.acquired_at DESC
			LIMIT 1`, auth.WorkspaceID, sessionID, artifact.ID).Scan(&pinned)
		if err == nil && pinned != "" {
			version = pinned
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		} else {
			version = artifact.CurrentVersion
		}
	}
	target, err := scanArtifactVersion(s.DB.QueryRow(ctx, "SELECT "+artifactVersionCols+" FROM artifact_versions WHERE artifact_id=$1 AND version=$2", artifact.ID, version))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Artifact version not found", map[string]any{"artifact_id": artifact.ID, "version": version})
	}
	if err != nil {
		return nil, err
	}

	maxChars := maxTokens * 4
	// The JS reference slices UTF-16 code units; runes are close enough for
	// agents and avoid splitting invalid UTF-8.
	var raw string
	truncated := false
	var fromVersion any

	if mode == "diff" {
		base, err := scanArtifactVersion(s.DB.QueryRow(ctx, "SELECT "+artifactVersionCols+" FROM artifact_versions WHERE artifact_id=$1 AND version=$2", artifact.ID, in.SinceVersion))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.NotFound("Base artifact version not found", map[string]any{"artifact_id": artifact.ID, "version": in.SinceVersion})
		}
		if err != nil {
			return nil, err
		}
		if target.Content == nil || base.Content == nil {
			return nil, apperr.Unprocessable("CONTENT_UNAVAILABLE", "Content is not stored in Context Broker; read the artifact directly", map[string]any{"artifact_id": artifact.ID, "version": target.Version})
		}
		patch := unifiedDiffLines(artifact.Ref, *base.Content, *target.Content, base.Version, target.Version, 2)
		raw, truncated = truncateText(patch, maxChars)
		fromVersion = in.SinceVersion
	} else {
		if target.Content == nil {
			return nil, apperr.Unprocessable("CONTENT_UNAVAILABLE", "Content is not stored in Context Broker; read the artifact directly", map[string]any{"artifact_id": artifact.ID, "version": target.Version})
		}
		content := []rune(*target.Content)
		start := 0
		if mode == "excerpt" && in.Focus != "" {
			idx := strings.Index(strings.ToLower(*target.Content), strings.ToLower(in.Focus))
			if idx >= 0 {
				// Convert byte index to rune index offset.
				runeIdx := utf8.RuneCountInString((*target.Content)[:idx])
				start = runeIdx - maxChars/4
				if start < 0 {
					start = 0
				}
			}
		}
		end := start + maxChars
		if end > len(content) {
			end = len(content)
		}
		slice := ""
		if start < len(content) {
			slice = string(content[start:end])
		}
		cutText, cutTruncated := truncateText(slice, maxChars)
		if start > 0 {
			raw = "…" + cutText
		} else {
			raw = cutText
		}
		truncated = start > 0 || cutTruncated || start+maxChars < len(content)
	}

	tokens := int(math.Max(1, math.Ceil(float64(utf8.RuneCountInString(raw))/4.0)))
	if truncated && tokens > maxTokens {
		tokens = maxTokens
	}
	return map[string]any{
		"artifact_id":  artifact.ID,
		"ref":          artifact.Ref,
		"version":      target.Version,
		"mode":         mode,
		"content_type": target.ContentType,
		"content":      raw,
		"tokens":       tokens,
		"truncated":    truncated,
		"trust":        target.Trust,
		"from_version": fromVersion,
	}, nil
}
