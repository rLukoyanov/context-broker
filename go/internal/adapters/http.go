package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/context-broker/context-broker/internal/domain"
	"github.com/context-broker/context-broker/internal/service"
)

const (
	maxFeedBytes    = 8 << 20 // 8 MiB safety limit for one HTTP feed response
	maxErrorSnippet = 300
)

// PollResult summarizes one polling pass over an HTTP feed.
type PollResult struct {
	Fetched   int `json:"fetched"`
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Failed    int `json:"failed"`
}

// HTTPPoller fetches a JSON task feed over HTTP, maps each item into the
// normalized adapter task shape and upserts it into the target pool.
type HTTPPoller struct {
	cfg         HTTPConfig
	svc         *service.Service
	client      *http.Client
	workspaceID string
}

// NewHTTPPoller validates cfg and builds a poller bound to svc. Tasks are
// imported into svc.Cfg.WorkspaceID (static config-file adapters).
func NewHTTPPoller(svc *service.Service, cfg HTTPConfig) (*HTTPPoller, error) {
	if svc == nil {
		return nil, fmt.Errorf("adapter %q: service is required", cfg.Name)
	}
	return newHTTPPoller(svc, cfg, svc.Cfg.WorkspaceID)
}

// NewHTTPPollerForWorkspace builds a poller importing tasks into an explicit
// workspace (DB-managed adapters can belong to any workspace).
func NewHTTPPollerForWorkspace(svc *service.Service, cfg HTTPConfig, workspaceID string) (*HTTPPoller, error) {
	if svc == nil {
		return nil, fmt.Errorf("adapter %q: service is required", cfg.Name)
	}
	if workspaceID == "" {
		workspaceID = svc.Cfg.WorkspaceID
	}
	return newHTTPPoller(svc, cfg, workspaceID)
}

func newHTTPPoller(svc *service.Service, cfg HTTPConfig, workspaceID string) (*HTTPPoller, error) {
	normalized, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	return &HTTPPoller{
		cfg:         normalized,
		svc:         svc,
		client:      &http.Client{Timeout: time.Duration(normalized.TimeoutSeconds) * time.Second},
		workspaceID: workspaceID,
	}, nil
}

// Name implements Source.
func (p *HTTPPoller) Name() string { return p.cfg.Name }

// Config returns the normalized adapter config.
func (p *HTTPPoller) Config() HTTPConfig { return p.cfg }

// PollOnce performs one fetch + import pass. Fetch/parse errors are returned as
// err; individual malformed items or validation failures are counted in
// Failed so one bad item does not block the rest of the feed.
func (p *HTTPPoller) PollOnce(ctx context.Context) (PollResult, error) {
	var res PollResult
	items, err := p.fetch(ctx)
	if err != nil {
		return res, err
	}
	res.Fetched = len(items)
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if p.skipItem(item) {
			res.Fetched--
			continue
		}
		input, err := p.mapItem(item)
		if err != nil {
			res.Failed++
			continue
		}
		workspaceID := p.workspaceID
		if workspaceID == "" {
			workspaceID = p.svc.Cfg.WorkspaceID
		}
		_, action, err := p.svc.UpsertExternalTask(ctx, workspaceID, input)
		if err != nil {
			res.Failed++
			continue
		}
		switch action {
		case "created":
			res.Created++
		case "updated":
			res.Updated++
		default:
			res.Unchanged++
		}
	}
	return res, nil
}

func (p *HTTPPoller) fetch(ctx context.Context) ([]any, error) {
	var reqBody io.Reader
	if len(p.cfg.Body) > 0 {
		reqBody = bytes.NewReader(p.cfg.Body)
	}
	req, err := http.NewRequestWithContext(ctx, p.cfg.Method, p.cfg.URL, reqBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	for k, v := range p.cfg.Headers {
		req.Header.Set(k, v)
	}
	if len(p.cfg.Body) > 0 && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "context-broker-adapter/"+p.cfg.Name)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", p.cfg.URL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read feed: %w", err)
	}
	if len(body) > maxFeedBytes {
		return nil, fmt.Errorf("feed response exceeds %d bytes", maxFeedBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("feed returned HTTP %d: %s", resp.StatusCode, snippet(body))
	}
	var data any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("decode feed JSON: %w", err)
	}
	rawItems, ok := valueAtPath(data, p.cfg.TasksPath)
	if !ok {
		return nil, fmt.Errorf("feed has no array at tasks_path %q", p.cfg.TasksPath)
	}
	items, ok := rawItems.([]any)
	if !ok {
		return nil, fmt.Errorf("value at tasks_path %q is not a JSON array", p.cfg.TasksPath)
	}
	return items, nil
}

// mapItem converts one remote feed item into an ExternalTaskInput.
func (p *HTTPPoller) mapItem(raw any) (domain.ExternalTaskInput, error) {
	item, ok := raw.(map[string]any)
	if !ok {
		return domain.ExternalTaskInput{}, fmt.Errorf("feed item is not an object")
	}
	base, err := p.convertItem(raw)
	if err != nil {
		return domain.ExternalTaskInput{}, err
	}
	normalized := make(map[string]any, len(base)+len(p.cfg.Defaults)+4)
	for k, v := range base {
		normalized[k] = v
	}
	for k, v := range p.cfg.Defaults {
		if _, exists := normalized[k]; !exists {
			normalized[k] = v
		}
	}
	for field, path := range p.cfg.FieldMap {
		if value, ok := valueAtPath(item, path); ok {
			normalized[field] = value
		}
	}
	normalized["pool_id"] = p.cfg.PoolID
	normalized["source"] = p.cfg.Source

	// external_id must be a string; numeric IDs from JSON feeds are converted.
	if v, exists := normalized["external_id"]; exists && v != nil {
		if s, ok := v.(string); ok {
			normalized["external_id"] = strings.TrimSpace(s)
		} else {
			normalized["external_id"] = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	if id, _ := normalized["external_id"].(string); id == "" {
		normalized["external_id"] = autoExternalID(item)
	}

	encoded, err := json.Marshal(normalized)
	if err != nil {
		return domain.ExternalTaskInput{}, fmt.Errorf("encode normalized item: %w", err)
	}
	var input domain.ExternalTaskInput
	if err := json.Unmarshal(encoded, &input); err != nil {
		return domain.ExternalTaskInput{}, fmt.Errorf("item does not match the task shape: %w", err)
	}
	return input, nil
}

// autoExternalID derives a stable identifier from an item that has no
// external_id, so repeated polls of the same feed do not duplicate the task.
func autoExternalID(item map[string]any) string {
	b, _ := json.Marshal(item) // encoding/json sorts map keys deterministically
	sum := sha256.Sum256(b)
	return "auto-" + hex.EncodeToString(sum[:8])
}

// valueAtPath resolves a dot-separated path (for example "fields.summary" or
// "items.0.title") inside decoded JSON. An empty path or "." returns the value
// itself, so a bare array feed can use tasks_path "".
func valueAtPath(root any, path string) (any, bool) {
	path = strings.TrimSpace(path)
	if path == "" || path == "." {
		return root, true
	}
	current := root
	for _, part := range strings.Split(path, ".") {
		if part == "" {
			continue
		}
		switch node := current.(type) {
		case map[string]any:
			next, ok := node[part]
			if !ok {
				return nil, false
			}
			current = next
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			current = node[idx]
		default:
			return nil, false
		}
	}
	return current, true
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > maxErrorSnippet {
		s = s[:maxErrorSnippet] + "…"
	}
	return s
}
