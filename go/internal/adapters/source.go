package adapters

import "context"

// Source is the polling contract implemented by pull adapters. HTTPPoller is
// the built-in implementation; future connectors (Jira, Linear, GitHub,
// Sentry, ...) can implement the same contract and feed tasks through
// service.UpsertExternalTask, reusing identity, validation and update rules.
type Source interface {
	// Name is the unique adapter name from configuration.
	Name() string
	// PollOnce fetches one batch from the external system and imports it.
	// Fetch/parse errors are returned as err; per-item problems are counted in
	// PollResult.Failed.
	PollOnce(ctx context.Context) (PollResult, error)
}

var _ Source = (*HTTPPoller)(nil)
