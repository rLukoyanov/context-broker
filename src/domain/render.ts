function asRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" ? (value as Record<string, unknown>) : {};
}

/**
 * Model-visible rendering of a next_task result.
 * Keep this concise: it is what the LLM sees in the MCP text block, while the full
 * structured payload stays available to the harness in structuredContent.
 */
export function renderNextTaskText(result: Record<string, unknown>): string {
  const reasons = Array.isArray(result.reason_codes) ? result.reason_codes.join(", ") : "";
  if (result.result === "no_task") {
    return `No task available (${reasons || "no reason"}). Retry after ${String(result.retry_after_ms ?? 5000)} ms.`;
  }
  const task = asRecord(result.task);
  const lease = asRecord(result.lease);
  const delta = asRecord(result.context_delta);
  const lines: string[] = [];
  lines.push(
    `Task ${String(task.id)} "${String(task.title)}". Lease ${String(lease.id)} (fencing_token ${String(lease.fencing_token)}, expires_at ${String(lease.expires_at)}).`
  );
  if (task.goal) lines.push(`Goal: ${String(task.goal)}`);
  if (Array.isArray(task.acceptance_criteria) && task.acceptance_criteria.length) {
    lines.push(`Acceptance: ${task.acceptance_criteria.map(String).join("; ")}`);
  }
  const alreadyAvailable = Array.isArray(delta.already_available) ? delta.already_available : [];
  if (alreadyAvailable.length) {
    lines.push(
      `Already in context (do not reload): ${alreadyAvailable
        .map((a) => `${String(asRecord(a).ref)}@${String(asRecord(a).version)}`)
        .join(", ")}`
    );
  }
  const mustRead = Array.isArray(delta.must_read) ? delta.must_read : [];
  if (mustRead.length) {
    lines.push(
      `Must read: ${mustRead
        .map((a) => `${String(asRecord(a).ref)}@${String(asRecord(a).version)} (${String(asRecord(a).tokens)} tokens)`)
        .join(", ")}`
    );
  }
  const mustRefresh = Array.isArray(delta.must_refresh) ? delta.must_refresh : [];
  if (mustRefresh.length) {
    lines.push(
      `Must refresh: ${mustRefresh
        .map((a) => `${String(asRecord(a).ref)} (${String(asRecord(a).from_version)} -> ${String(asRecord(a).to_version)})`)
        .join(", ")}`
    );
  }
  const shouldRead = Array.isArray(delta.should_read) ? delta.should_read : [];
  if (shouldRead.length) {
    lines.push(`Should read: ${shouldRead.map((a) => `${String(asRecord(a).ref)}@${String(asRecord(a).version)}`).join(", ")}`);
  }
  const optional = Array.isArray(delta.optional) ? delta.optional : [];
  if (optional.length) {
    lines.push(`Optional: ${optional.map((a) => `${String(asRecord(a).ref)}@${String(asRecord(a).version)}`).join(", ")}`);
  }
  lines.push(
    `Finish with complete_task(lease_id="${String(lease.id)}", fencing_token=${String(lease.fencing_token)}, summary="...", verification={"checks":[...]}). Renew the lease before it expires if needed.`
  );
  return lines.join("\n");
}
