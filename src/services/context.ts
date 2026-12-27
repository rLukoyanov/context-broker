import { createPatch } from "diff";
import { pool } from "../db.js";
import { notFound, unprocessable } from "../errors.js";
import { assertSessionAccess, type AuthContext } from "../auth.js";
import type { GetContextInput } from "../schemas.js";
import type { ArtifactRow, ArtifactVersionRow } from "../domain/model.js";

function hasAclAccess(acl: string[], subjects: string[]): boolean {
  if (acl.length === 0 || subjects.length === 0) return false;
  const subjectSet = new Set(subjects);
  return acl.some((entry) => subjectSet.has(entry));
}

function truncate(text: string, maxChars: number): { text: string; truncated: boolean } {
  if (text.length <= maxChars) return { text, truncated: false };
  return { text: `${text.slice(0, Math.max(0, maxChars))}\n...[truncated]`, truncated: true };
}

export async function getContext(auth: AuthContext, sessionId: string, input: GetContextInput) {
  assertSessionAccess(auth, sessionId);
  const workspaceId = auth.workspaceId;
  const sessionRes = await pool.query<{ acl_subjects: string[] }>(
    "SELECT acl_subjects FROM sessions WHERE workspace_id = $1 AND id = $2",
    [workspaceId, sessionId]
  );
  const session = sessionRes.rows[0];
  if (!session) throw notFound("Session not found", { session_id: sessionId });

  const artifactRes = input.artifact_id
    ? await pool.query<ArtifactRow>("SELECT * FROM artifacts WHERE workspace_id = $1 AND id = $2", [workspaceId, input.artifact_id])
    : await pool.query<ArtifactRow>("SELECT * FROM artifacts WHERE workspace_id = $1 AND ref = $2", [workspaceId, input.ref]);
  const artifact = artifactRes.rows[0];
  if (!artifact || !hasAclAccess(artifact.acl ?? [], session.acl_subjects ?? [])) {
    throw notFound("Artifact not found", { artifact_id: input.artifact_id, ref: input.ref });
  }

  let version = input.version;
  if (!version) {
    const pinned = await pool.query<{ version: string }>(
      `SELECT pa->>'version' AS version
         FROM leases l
         CROSS JOIN LATERAL jsonb_array_elements(l.pinned_artifacts) pa
        WHERE l.workspace_id = $1 AND l.session_id = $2
          AND l.status IN ('active', 'submitted')
          AND pa->>'artifact_id' = $3
        ORDER BY l.acquired_at DESC
        LIMIT 1`,
      [workspaceId, sessionId, artifact.id]
    );
    version = pinned.rows[0]?.version ?? artifact.current_version;
  }
  const targetRes = await pool.query<ArtifactVersionRow>(
    "SELECT * FROM artifact_versions WHERE artifact_id = $1 AND version = $2",
    [artifact.id, version]
  );
  const target = targetRes.rows[0];
  if (!target) throw notFound("Artifact version not found", { artifact_id: artifact.id, version });

  const maxChars = Math.max(4, input.max_tokens * 4);
  let raw = "";
  let truncated = false;

  if (input.mode === "diff") {
    if (!input.since_version) {
      throw unprocessable("VALIDATION_ERROR", "since_version is required for diff mode");
    }
    const baseRes = await pool.query<ArtifactVersionRow>(
      "SELECT * FROM artifact_versions WHERE artifact_id = $1 AND version = $2",
      [artifact.id, input.since_version]
    );
    const base = baseRes.rows[0];
    if (!base) throw notFound("Base artifact version not found", { artifact_id: artifact.id, version: input.since_version });
    if (target.content === null || target.content === undefined || base.content === null || base.content === undefined) {
      throw unprocessable("CONTENT_UNAVAILABLE", "Content is not stored in Context Broker; read the artifact directly", {
        artifact_id: artifact.id,
        version: target.version,
      });
    }
    const patch = createPatch(artifact.ref, base.content, target.content, base.version, target.version, { context: 2 });
    const cut = truncate(patch, maxChars);
    raw = cut.text;
    truncated = cut.truncated;
  } else {
    if (target.content === null || target.content === undefined) {
      throw unprocessable("CONTENT_UNAVAILABLE", "Content is not stored in Context Broker; read the artifact directly", {
        artifact_id: artifact.id,
        version: target.version,
      });
    }
    let content = target.content;
    let start = 0;
    if (input.mode === "excerpt" && input.focus) {
      const index = content.toLowerCase().indexOf(input.focus.toLowerCase());
      if (index >= 0) start = Math.max(0, index - Math.floor(maxChars / 4));
    }
    const slice = content.slice(start, start + maxChars);
    const cut = truncate(slice, maxChars);
    raw = `${start > 0 ? "…" : ""}${cut.text}`;
    truncated = start > 0 || cut.truncated || start + maxChars < content.length;
  }

  const tokens = Math.max(1, Math.ceil(raw.length / 4));
  return {
    artifact_id: artifact.id,
    ref: artifact.ref,
    version: target.version,
    mode: input.mode,
    content_type: target.content_type,
    content: raw,
    tokens: truncated ? Math.min(tokens, input.max_tokens) : tokens,
    truncated,
    trust: target.trust,
    from_version: input.mode === "diff" ? input.since_version : null,
  };
}
