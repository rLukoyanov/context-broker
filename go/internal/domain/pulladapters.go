package domain

import (
	"encoding/json"
	"time"
)

// PullAdapterInput is the body of POST /v1/adapters/pull and
// PUT /v1/adapters/pull/{adapterId}. On update, omitting Headers (null/absent)
// preserves the stored headers; passing an explicit object replaces them.
type PullAdapterInput struct {
	Name            string            `json:"name"`
	Type            string            `json:"type,omitempty"`
	PoolID          string            `json:"pool_id"`
	URL             string            `json:"url,omitempty"`
	Path            string            `json:"path,omitempty"`
	Method          string            `json:"method,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Body            json.RawMessage   `json:"body,omitempty"`
	IntervalSeconds int               `json:"interval_seconds,omitempty"`
	TimeoutSeconds  int               `json:"timeout_seconds,omitempty"`
	TasksPath       string            `json:"tasks_path,omitempty"`
	Source          string            `json:"source,omitempty"`
	FieldMap        map[string]string `json:"field_map,omitempty"`
	Defaults        map[string]any    `json:"defaults,omitempty"`
	Enabled         *bool             `json:"enabled,omitempty"`
}

// PullAdapterRow is one stored adapter row (includes secret header values; for
// internal manager/DB use only, never returned directly by the API).
type PullAdapterRow struct {
	ID              string
	WorkspaceID     string
	Name            string
	Type            string
	PoolID          string
	URL             string
	Path            string
	Method          string
	Headers         map[string]string
	Body            json.RawMessage
	IntervalSeconds int
	TimeoutSeconds  int
	TasksPath       string
	Source          string
	FieldMap        map[string]string
	Defaults        map[string]any
	Enabled         bool
	Revision        int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// PullAdapterView is the safe API representation: header names are exposed
// (headers_set) but header values/tokens are never returned.
type PullAdapterView struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Type            string            `json:"type"`
	PoolID          string            `json:"pool_id"`
	URL             string            `json:"url,omitempty"`
	Path            string            `json:"path,omitempty"`
	Method          string            `json:"method"`
	HeadersSet      []string          `json:"headers_set"`
	Body            json.RawMessage   `json:"body,omitempty"`
	IntervalSeconds int               `json:"interval_seconds"`
	TimeoutSeconds  int               `json:"timeout_seconds"`
	TasksPath       string            `json:"tasks_path"`
	Source          string            `json:"source"`
	FieldMap        map[string]string `json:"field_map"`
	Defaults        map[string]any    `json:"defaults"`
	Enabled         bool              `json:"enabled"`
	Revision        int               `json:"revision"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}
