// Package domain holds the pure Context Broker rules: entity types and JSON
// views, lease/path-lock overlap, context-delta construction, scoring v0 and
// the compact model-visible next_task renderer.
//
// The package has no database, HTTP or clock dependency: callers pass `now`
// explicitly. That keeps scheduling economics unit-testable and makes the
// same rules reusable outside the HTTP server (for example in simulations).
package domain
