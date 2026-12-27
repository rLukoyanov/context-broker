/**
 * Lock keys are exact resource keys (repo://shop/foo.go) or prefix keys ending with "/"
 * (repo://shop/pkg/). Two keys conflict when equal or one prefix contains the other.
 */
export function lockKeysOverlap(a: string, b: string): boolean {
  if (!a || !b) return false;
  if (a === b) return true;
  if (a.endsWith("/") && b.startsWith(a)) return true;
  if (b.endsWith("/") && a.startsWith(b)) return true;
  return false;
}

export function writeScopeConflicts(writeScope: string[] | null | undefined, activeLockKeys: string[]): boolean {
  if (!writeScope || writeScope.length === 0) return false;
  return writeScope.some((scope) => activeLockKeys.some((active) => lockKeysOverlap(scope, active)));
}

/** True if a write-scope key covers an artifact ref (used for manifest invalidation). */
export function scopeCoversRef(scope: string, ref: string): boolean {
  return lockKeysOverlap(scope, ref);
}
