package adapters

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/context-broker/context-broker/internal/service"
)

// Status is the admin-visible runtime state of one configured adapter.
type Status struct {
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	PoolID          string     `json:"pool_id"`
	URL             string     `json:"url"`
	Source          string     `json:"source"`
	Enabled         bool       `json:"enabled"`
	IntervalSeconds int        `json:"interval_seconds"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastSuccessAt   *time.Time `json:"last_success_at,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	Fetched         int        `json:"fetched"`
	Created         int        `json:"created"`
	Updated         int        `json:"updated"`
	Unchanged       int        `json:"unchanged"`
	Failed          int        `json:"failed"`
}

type managedAdapter struct {
	poller *HTTPPoller
	status Status
}

// Manager owns the configured pull adapters and runs their polling loops.
type Manager struct {
	svc     *service.Service
	entries []*managedAdapter
	mu      sync.Mutex
	wg      sync.WaitGroup
}

// NewManager validates cfg, builds pollers and prepares statuses. Polling is
// not started until Start is called.
func NewManager(svc *service.Service, cfg Config) (*Manager, error) {
	normalized, err := NormalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	m := &Manager{svc: svc}
	for _, ac := range normalized.Adapters {
		poller, err := NewHTTPPoller(svc, ac)
		if err != nil {
			return nil, err
		}
		m.entries = append(m.entries, &managedAdapter{
			poller: poller,
			status: Status{
				Name: ac.Name, Type: ac.Type, PoolID: ac.PoolID, URL: ac.URL, Source: ac.Source,
				Enabled: ac.enabled(), IntervalSeconds: ac.IntervalSeconds,
			},
		})
	}
	return m, nil
}

// Start launches one goroutine per enabled adapter. Each adapter polls once
// immediately, then every interval_seconds, until ctx is canceled. It returns
// immediately; all loops stop when ctx is canceled.
func (m *Manager) Start(ctx context.Context) {
	for _, entry := range m.entries {
		if !entry.status.Enabled {
			continue
		}
		m.wg.Add(1)
		go func(entry *managedAdapter) {
			defer m.wg.Done()
			m.run(ctx, entry)
		}(entry)
	}
}

// Wait blocks until all polling loops started by Start have returned. Call it
// after canceling the context passed to Start, before closing the DB pool.
func (m *Manager) Wait() { m.wg.Wait() }

func (m *Manager) run(ctx context.Context, entry *managedAdapter) {
	cfg := entry.poller.Config()
	slog.Info("adapter started", "adapter", cfg.Name, "source", cfg.Source, "pool_id", cfg.PoolID, "url", cfg.URL, "interval_seconds", cfg.IntervalSeconds)
	m.pollOnce(ctx, entry)
	ticker := time.NewTicker(time.Duration(cfg.IntervalSeconds) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.pollOnce(ctx, entry)
		}
	}
}

func (m *Manager) pollOnce(ctx context.Context, entry *managedAdapter) {
	res, err := entry.poller.PollOnce(ctx)
	now := time.Now().UTC()
	m.mu.Lock()
	entry.status.LastRunAt = &now
	entry.status.Fetched = res.Fetched
	entry.status.Created = res.Created
	entry.status.Updated = res.Updated
	entry.status.Unchanged = res.Unchanged
	entry.status.Failed = res.Failed
	if err != nil {
		entry.status.LastError = err.Error()
	} else {
		entry.status.LastError = ""
		entry.status.LastSuccessAt = &now
	}
	name := entry.status.Name
	m.mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("adapter poll failed", "adapter", name, "error", err)
		}
		return
	}
	if res.Failed > 0 {
		slog.Warn("adapter poll completed with rejected items", "adapter", name, "fetched", res.Fetched, "failed", res.Failed)
	} else {
		slog.Info("adapter poll completed", "adapter", name, "fetched", res.Fetched, "created", res.Created, "updated", res.Updated, "unchanged", res.Unchanged)
	}
}

// Statuses returns a snapshot of all configured adapters in config order.
func (m *Manager) Statuses() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.entries))
	for _, entry := range m.entries {
		out = append(out, entry.status)
	}
	return out
}
