import { pool, withTransaction } from "../db.js";
import { conflict, notFound, validationError } from "../errors.js";
import { newId, iso } from "../utils.js";
import type { ArtifactVersionCreateInput } from "../schemas.js";
import {
  serializeArtifact,
  serializeArtifactVersion,
  type ArtifactRow,
  type ArtifactVersionRow,
} from "../domain/model.js";

function versionMeta(row: ArtifactVersionRow) {
  const full = serializeArtifactVersion(row);
  const { content: _content, content_uri: _uri, ...meta } = full;
  return meta;
}

export async function registerArtifactVersion(workspaceId: string, input: ArtifactVersionCreateInput) {
  return withTransaction(async (client) => {
    let artifact: ArtifactRow | undefined;
    if (input.artifact_id) {
      const found = await client.query<ArtifactRow>(
        "SELECT * FROM artifacts WHERE workspace_id = $1 AND id = $2 FOR UPDATE",
        [workspaceId, input.artifact_id]
      );
      artifact = found.rows[0];
      if (!artifact) throw notFound("Artifact not found", { artifact_id: input.artifact_id });
      if (artifact.ref !== input.ref) {
        throw validationError("ref does not match the existing artifact", { artifact_id: artifact.id, ref: artifact.ref });
      }
    } else {
      const found = await client.query<ArtifactRow>(
        "SELECT * FROM artifacts WHERE workspace_id = $1 AND ref = $2 FOR UPDATE",
        [workspaceId, input.ref]
      );
      artifact = found.rows[0];
    }

    const now = new Date();
    if (!artifact) {
      const id = newId("art");
      const inserted = await client.query<ArtifactRow>(
        `INSERT INTO artifacts
           (id, workspace_id, ref, kind, current_version, size_tokens, acl, trust, metadata, created_at, updated_at)
         VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9::jsonb,$10,$10)
         RETURNING *`,
        [
          id,
          workspaceId,
          input.ref,
          input.kind,
          input.version,
          input.size_tokens,
          JSON.stringify(input.acl ?? []),
          input.trust,
          JSON.stringify(input.metadata ?? {}),
          now,
        ]
      );
      artifact = inserted.rows[0]!;
      const version = await client.query<ArtifactVersionRow>(
        `INSERT INTO artifact_versions
           (artifact_id, version, size_tokens, content, content_uri, content_type, trust, created_at)
         VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING *`,
        [
          artifact.id,
          input.version,
          input.size_tokens,
          input.content ?? null,
          input.content_uri ?? null,
          input.content_type ?? null,
          input.trust,
          now,
        ]
      );
      return { artifact: serializeArtifact(artifact), version_record: serializeArtifactVersion(version.rows[0]!) };
    }

    const existingVersion = await client.query<ArtifactVersionRow>(
      "SELECT * FROM artifact_versions WHERE artifact_id = $1 AND version = $2",
      [artifact.id, input.version]
    );
    const existing = existingVersion.rows[0];
    if (existing) {
      const same =
        existing.size_tokens === input.size_tokens &&
        existing.content === (input.content ?? null) &&
        existing.content_uri === (input.content_uri ?? null) &&
        existing.content_type === (input.content_type ?? null);
      if (!same) {
        throw conflict("ARTIFACT_VERSION_CONFLICT", "This artifact version already exists with different content or metadata", {
          artifact_id: artifact.id,
          version: input.version,
        });
      }
      return { artifact: serializeArtifact(artifact), version_record: serializeArtifactVersion(existing) };
    }

    const insertedVersion = await client.query<ArtifactVersionRow>(
      `INSERT INTO artifact_versions
         (artifact_id, version, size_tokens, content, content_uri, content_type, trust, created_at)
       VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING *`,
      [
        artifact.id,
        input.version,
        input.size_tokens,
        input.content ?? null,
        input.content_uri ?? null,
        input.content_type ?? null,
        input.trust,
        now,
      ]
    );
    const updated = await client.query<ArtifactRow>(
      `UPDATE artifacts SET
         current_version = $3,
         size_tokens = $4,
         trust = $5,
         acl = COALESCE($6::jsonb, acl),
         metadata = COALESCE($7::jsonb, metadata),
         revision = revision + 1,
         updated_at = $8
       WHERE workspace_id = $1 AND id = $2
       RETURNING *`,
      [
        workspaceId,
        artifact.id,
        input.version,
        input.size_tokens,
        input.trust,
        input.acl ? JSON.stringify(input.acl) : null,
        input.metadata ? JSON.stringify(input.metadata) : null,
        now,
      ]
    );
    return { artifact: serializeArtifact(updated.rows[0]!), version_record: serializeArtifactVersion(insertedVersion.rows[0]!) };
  });
}

export async function getArtifactRow(workspaceId: string, artifactId: string): Promise<ArtifactRow> {
  const result = await pool.query<ArtifactRow>("SELECT * FROM artifacts WHERE workspace_id = $1 AND id = $2", [workspaceId, artifactId]);
  const row = result.rows[0];
  if (!row) throw notFound("Artifact not found", { artifact_id: artifactId });
  return row;
}

export async function getArtifact(workspaceId: string, artifactId: string) {
  return serializeArtifact(await getArtifactRow(workspaceId, artifactId));
}

export async function getArtifactVersionMeta(workspaceId: string, artifactId: string, version: string) {
  const result = await pool.query<ArtifactVersionRow & { artifact_workspace_id: string }>(
    `SELECT av.*, a.workspace_id AS artifact_workspace_id
       FROM artifact_versions av JOIN artifacts a ON a.id = av.artifact_id
      WHERE a.workspace_id = $1 AND av.artifact_id = $2 AND av.version = $3`,
    [workspaceId, artifactId, version]
  );
  const row = result.rows[0];
  if (!row) throw notFound("Artifact version not found", { artifact_id: artifactId, version });
  return { ...versionMeta(row), created_at: iso(row.created_at) };
}
