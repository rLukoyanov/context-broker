package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func stringPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *Service) RegisterArtifactVersion(ctx context.Context, workspaceID string, in domain.ArtifactVersionInput) (map[string]any, error) {
	kind := in.Kind
	if kind == "" {
		kind = "file"
	}
	switch kind {
	case "file", "symbol", "diff", "doc", "issue", "test_result", "note", "dataset", "other":
	default:
		return nil, apperr.Validation("invalid artifact kind: "+kind, nil)
	}
	trust := in.Trust
	if trust == "" {
		trust = "source_code"
	}
	switch trust {
	case "source_code", "user_input", "external", "derived", "system":
	default:
		return nil, apperr.Validation("invalid trust value: "+trust, nil)
	}
	if strings.TrimSpace(in.Ref) == "" || strings.TrimSpace(in.Version) == "" {
		return nil, apperr.Validation("ref and version are required", nil)
	}
	if in.SizeTokens < 0 {
		return nil, apperr.Validation("size_tokens must be >= 0", nil)
	}
	var response map[string]any
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		var artifact *domain.ArtifactRow
		var err error
		if in.ArtifactID != "" {
			artifact, err = getArtifact(ctx, tx, workspaceID, in.ArtifactID, true)
			if err != nil {
				return err
			}
			if artifact.Ref != in.Ref {
				return apperr.Validation("ref does not match the existing artifact", map[string]any{"artifact_id": artifact.ID, "ref": artifact.Ref})
			}
		} else {
			row := tx.QueryRow(ctx, "SELECT "+artifactCols+" FROM artifacts WHERE workspace_id=$1 AND ref=$2 FOR UPDATE", workspaceID, in.Ref)
			artifact, err = scanArtifact(row)
			if errors.Is(err, pgx.ErrNoRows) {
				artifact = nil
			} else if err != nil {
				return err
			}
		}

		now := s.now()
		if artifact == nil {
			id := newID("art")
			acl := in.ACL
			if acl == nil {
				acl = []string{}
			}
			meta := in.Metadata
			if meta == nil {
				meta = map[string]any{}
			}
			metaJSON, _ := json.Marshal(meta)
			row := tx.QueryRow(ctx, `INSERT INTO artifacts
				(id, workspace_id, ref, kind, current_version, size_tokens, acl, trust, metadata, created_at, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$10) RETURNING `+artifactCols,
				id, workspaceID, in.Ref, kind, in.Version, in.SizeTokens, normalizeStringSlice(acl), trust, metaJSON, now)
			artifact, err = scanArtifact(row)
			if err != nil {
				return err
			}
			vrow := tx.QueryRow(ctx, `INSERT INTO artifact_versions
				(artifact_id, version, size_tokens, content, content_uri, content_type, trust, created_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+artifactVersionCols,
				artifact.ID, in.Version, in.SizeTokens, in.Content, in.ContentURI, in.ContentType, trust, now)
			version, err := scanArtifactVersion(vrow)
			if err != nil {
				return err
			}
			response = map[string]any{"artifact": artifact.View(), "version_record": version.RecordView()}
			return nil
		}

		existingRow := tx.QueryRow(ctx, "SELECT "+artifactVersionCols+" FROM artifact_versions WHERE artifact_id=$1 AND version=$2", artifact.ID, in.Version)
		existing, err := scanArtifactVersion(existingRow)
		if err == nil {
			same := existing.SizeTokens == in.SizeTokens &&
				stringPtrEqual(existing.Content, in.Content) &&
				stringPtrEqual(existing.ContentURI, in.ContentURI) &&
				stringPtrEqual(existing.ContentType, in.ContentType)
			if !same {
				return apperr.Conflict("ARTIFACT_VERSION_CONFLICT", "This artifact version already exists with different content or metadata", map[string]any{"artifact_id": artifact.ID, "version": in.Version})
			}
			response = map[string]any{"artifact": artifact.View(), "version_record": existing.RecordView()}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		vrow := tx.QueryRow(ctx, `INSERT INTO artifact_versions
			(artifact_id, version, size_tokens, content, content_uri, content_type, trust, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+artifactVersionCols,
			artifact.ID, in.Version, in.SizeTokens, in.Content, in.ContentURI, in.ContentType, trust, now)
		version, err := scanArtifactVersion(vrow)
		if err != nil {
			return err
		}
		var aclParam any
		if in.ACL != nil {
			aclParam = normalizeStringSlice(in.ACL)
		}
		var metaParam any
		if in.Metadata != nil {
			b, _ := json.Marshal(in.Metadata)
			metaParam = b
		}
		urow := tx.QueryRow(ctx, `UPDATE artifacts SET
			current_version=$3, size_tokens=$4, trust=$5,
			acl = COALESCE($6, acl), metadata = COALESCE($7, metadata),
			revision = revision + 1, updated_at=$8
			WHERE workspace_id=$1 AND id=$2 RETURNING `+artifactCols,
			workspaceID, artifact.ID, in.Version, in.SizeTokens, trust, aclParam, metaParam, now)
		updated, err := scanArtifact(urow)
		if err != nil {
			return err
		}
		response = map[string]any{"artifact": updated.View(), "version_record": version.RecordView()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return response, nil
}

func (s *Service) GetArtifact(ctx context.Context, workspaceID, artifactID string) (*domain.ArtifactView, error) {
	a, err := getArtifact(ctx, s.DB, workspaceID, artifactID, false)
	if err != nil {
		return nil, err
	}
	v := a.View()
	return &v, nil
}

func (s *Service) GetArtifactVersionMeta(ctx context.Context, workspaceID, artifactID, version string) (*domain.VersionMetaView, error) {
	var meta domain.VersionMetaView
	err := s.DB.QueryRow(ctx, `SELECT av.artifact_id, av.version, av.size_tokens, av.content_type, av.trust, av.created_at
		FROM artifact_versions av JOIN artifacts a ON a.id=av.artifact_id
		WHERE a.workspace_id=$1 AND av.artifact_id=$2 AND av.version=$3`, workspaceID, artifactID, version).
		Scan(&meta.ArtifactID, &meta.Version, &meta.SizeTokens, &meta.ContentType, &meta.Trust, &meta.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("Artifact version not found", map[string]any{"artifact_id": artifactID, "version": version})
	}
	if err != nil {
		return nil, err
	}
	return &meta, nil
}
