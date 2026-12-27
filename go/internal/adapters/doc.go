// Package adapters supplies tasks to Context Broker from external systems.
//
// Two generic HTTP adapters are built in:
//
//   - HTTP push (see httpapi adapter endpoints): any system can POST normalized
//     tasks to /v1/adapters/http/tasks; tasks are deduplicated by
//     (source, external_id).
//   - HTTP pull (this package): a background poller periodically GETs a JSON
//     feed, maps remote fields with field_map/defaults and upserts tasks into a
//     target pool via service.UpsertExternalTask.
//
// Both adapters normalize into the same ExternalTaskInput and therefore share
// validation, identity and update semantics with the control-plane task API.
// Adding a connector for Jira/Linear/GitHub later means implementing the same
// fetch-and-map step in this package (Source interface) without touching the
// scheduler or lease code.
package adapters
