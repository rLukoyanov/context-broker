// Package service implements the Context Broker application layer: pools,
// tasks, artifacts, sessions/manifests, the pull scheduler, leases and
// verification, decisions, usage accounting and metrics.
//
// All state transitions run in PostgreSQL transactions. Scheduling a lease
// takes a transaction-scoped advisory lock (global in the MVP) so candidate
// selection, quota/path-lock checks, task update and lease creation commit
// atomically; path locks and lease rows provide the fencing guarantees that
// outlive that lock. Idempotent runtime mutations serialize on a session-level
// advisory lock held on a dedicated pooled connection and store their response
// in idempotency_keys.
package service
