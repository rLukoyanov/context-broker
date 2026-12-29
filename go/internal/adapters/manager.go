package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/context-broker/context-broker/internal/service"
)

// ErrAdapterNotFound is returned by PollNow when the requested DB-managed
// adapter is not (yet) known to the manager or belongs to another workspace.
var ErrAdapterNotFound = errors.New("pull adapter not found")

const dbSyncInterval = 2 * time.Second

// Status is the admin-visible runtime state of one configured adapter.
type Status struct {
	ID              string     `json:"id,omitempty"`
	Managed         bool       `json:"managed"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	PoolID          string     `json:"pool_id"`
	URL             string     `json:"url"`
	Path            string     `json:"path,omitempty"`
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

type managedPoller interface {
	PollOnce(context.Context) (PollResult, error)
	Config() HTTPConfig
}

type managedAdapter struct {
	key         string
	id          string
	workspaceID string
	managed     bool
	fingerprint string
	poller      managedPoller
	status      Status
	cancel      context.CancelFunc
}

// Manager owns the configured pull adapters (static config-file ones plus
// DB-managed ones) and runs their polling loops.
type Manager struct {
	svc        *service.Service
	mu         sync.Mutex
	entries    map[string]*managedAdapter
	staticKeys []string
	baseCtx    context.Context
	started    bool
	wg         sync.WaitGroup
}

// NewManager validates cfg, builds pollers and prepares statuses. Polling is
// not started until Start is called.
func NewManager(svc *service.Service, cfg Config) (*Manager, error) {
	normalized, err := NormalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	m := &Manager{svc: svc, entries: map[string]*managedAdapter{}}
	for _, ac := range normalized.Adapters {
		var poller managedPoller
		var err error
		if ac.Type == "openspec" {
			poller, err = NewOpenSpecPollerForWorkspace(svc, ac, svc.Cfg.WorkspaceID)
		} else {
			poller, err = NewHTTPPoller(svc, ac)
		}
		if err != nil {
			return nil, err
		}
		key := "static:" + ac.Name
		m.staticKeys = append(m.staticKeys, key)
		m.entries[key] = &managedAdapter{
			key: key, poller: poller,
			status: Status{
				Managed: false, Name: ac.Name, Type: ac.Type, PoolID: ac.PoolID, URL: ac.URL, Path: ac.Path, Source: ac.Source,
				Enabled: ac.enabled(), IntervalSeconds: ac.IntervalSeconds,
			},
		}
	}
	return m, nil
}

// Start syncs DB-managed adapters, launches one goroutine per enabled adapter
// and starts the periodic DB sync watcher. Each adapter polls once immediately,
// then every interval_seconds, until ctx is canceled. It returns immediately.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	m.baseCtx = ctx
	m.started = true
	m.mu.Unlock()
	if m.svc != nil {
		if err := m.Sync(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("adapter db sync failed", "error", err)
		}
	}
	m.mu.Lock()
	for _, entry := range m.entries {
		m.startEntryLocked(entry)
	}
	m.mu.Unlock()
	if m.svc != nil {
		m.wg.Add(1)
		go m.watchDB(ctx)
	}
}

func (m *Manager) watchDB(ctx context.Context) {
	defer m.wg.Done()
	ticker := time.NewTicker(dbSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.Sync(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("adapter db sync failed", "error", err)
			}
		}
	}
}

// Sync reconciles DB-managed adapters with the stored pull_adapters rows:
// new rows are started, changed/disabled ones are replaced, removed rows are
// stopped. Static config-file adapters are never touched. It is safe to call
// from HTTP handlers after CRUD operations.
func (m *Manager) Sync(ctx context.Context) error {
	if m.svc == nil {
		return nil
	}
	rows, err := m.svc.ListPullAdaptersForManager(ctx)
	if err != nil {
		return err
	}
	desired := map[string]*managedAdapter{}
	for _, row := range rows {
		enabled := row.Enabled
		cfg := HTTPConfig{
			Name: row.Name, Type: row.Type, PoolID: row.PoolID, URL: row.URL, Path: row.Path, Method: row.Method,
			Headers: row.Headers, Body: row.Body, IntervalSeconds: row.IntervalSeconds, TimeoutSeconds: row.TimeoutSeconds,
			TasksPath: row.TasksPath, Source: row.Source, FieldMap: row.FieldMap, Defaults: row.Defaults, Enabled: &enabled,
		}
		norm, err := NormalizeConfig(Config{Adapters: []HTTPConfig{cfg}})
		if err != nil {
			slog.Warn("pull adapter config invalid", "adapter_id", row.ID, "error", err)
			continue
		}
		nc := norm.Adapters[0]
		fpBytes, _ := json.Marshal(struct {
			WorkspaceID string
			Config      HTTPConfig
		}{row.WorkspaceID, nc})
		fp := string(fpBytes)
		desired[row.ID] = &managedAdapter{
			key: row.ID, id: row.ID, workspaceID: row.WorkspaceID, managed: true, fingerprint: fp,
			status: Status{
				ID: row.ID, Managed: true, Name: nc.Name, Type: nc.Type, PoolID: nc.PoolID, URL: nc.URL, Path: nc.Path,
				Source: nc.Source, Enabled: nc.enabled(), IntervalSeconds: nc.IntervalSeconds,
			},
		}
		m.mu.Lock()
		existing := m.entries[row.ID]
		if existing != nil && existing.managed && existing.fingerprint == fp {
			m.mu.Unlock()
			continue
		}
		if existing != nil {
			m.stopEntryLocked(existing)
			delete(m.entries, row.ID)
		}
		var poller managedPoller
		if nc.Type == "openspec" {
			poller, err = NewOpenSpecPollerForWorkspace(m.svc, nc, row.WorkspaceID)
		} else {
			poller, err = NewHTTPPollerForWorkspace(m.svc, nc, row.WorkspaceID)
		}
		if err != nil {
			m.mu.Unlock()
			slog.Warn("pull adapter poller init failed", "adapter_id", row.ID, "error", err)
			continue
		}
		entry := desired[row.ID]
		entry.poller = poller
		m.entries[row.ID] = entry
		if m.started && entry.status.Enabled {
			m.startEntryLocked(entry)
		}
		m.mu.Unlock()
	}
	// Stop DB-managed entries that disappeared.
	m.mu.Lock()
	for key, entry := range m.entries {
		if !entry.managed {
			continue
		}
		if _, ok := desired[key]; !ok {
			m.stopEntryLocked(entry)
			delete(m.entries, key)
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) startEntryLocked(entry *managedAdapter) {
	if !m.started || !entry.status.Enabled || entry.cancel != nil || m.baseCtx == nil || m.baseCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(m.baseCtx)
	entry.cancel = cancel
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.run(ctx, entry)
	}()
}

func (m *Manager) stopEntryLocked(entry *managedAdapter) {
	if entry.cancel != nil {
		entry.cancel()
		entry.cancel = nil
	}
}

// Wait blocks until all polling loops and the DB watcher have returned. Call it
// after canceling the context passed to Start, before closing the DB pool.
func (m *Manager) Wait() { m.wg.Wait() }

// PollNow runs one synchronous poll for a DB-managed adapter and returns its
// updated runtime status. Poll errors are recorded in status.LastError (the
// error return is only for unknown adapters/context issues).
func (m *Manager) PollNow(ctx context.Context, workspaceID, adapterID string) (Status, error) {
	m.mu.Lock()
	var target *managedAdapter
	for _, entry := range m.entries {
		if entry.managed && entry.id == adapterID && entry.workspaceID == workspaceID {
			target = entry
			break
		}
	}
	m.mu.Unlock()
	if target == nil {
		return Status{}, ErrAdapterNotFound
	}
	m.pollOnce(ctx, target)
	m.mu.Lock()
	defer m.mu.Unlock()
	return target.status, nil
}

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

// Statuses returns a snapshot of all adapters: static config ones first in
// config order, then DB-managed ones sorted by name.
func (m *Manager) Statuses() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Status, 0, len(m.entries))
	for _, key := range m.staticKeys {
		if entry := m.entries[key]; entry != nil {
			out = append(out, entry.status)
		}
	}
	managed := make([]*managedAdapter, 0)
	for _, entry := range m.entries {
		if entry.managed {
			managed = append(managed, entry)
		}
	}
	sort.Slice(managed, func(i, j int) bool {
		if managed[i].status.Name != managed[j].status.Name {
			return managed[i].status.Name < managed[j].status.Name
		}
		return managed[i].id < managed[j].id
	})
	for _, entry := range managed {
		out = append(out, entry.status)
	}
	return out
}
