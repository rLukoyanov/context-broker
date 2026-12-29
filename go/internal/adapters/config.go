package adapters

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

var sourceNameRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,100}$`)

// Config is the adapters file / CB_ADAPTERS_JSON structure.
type Config struct {
	Adapters []HTTPConfig `json:"adapters"`
}

// HTTPConfig describes one HTTP pull adapter.
//
// The remote endpoint may return either a JSON array of task objects or an
// object containing that array at TasksPath (default "tasks"; use "." for a
// bare top-level array). Each item is
// normalized into a Context Broker task:
//
//  1. start from the item's top-level keys;
//  2. fill missing keys from Defaults;
//  3. overlay FieldMap fields (normalized field name -> dot path in item);
//  4. force pool_id = PoolID and source = Source;
//  5. if external_id is still empty, derive a stable hash from the item.
type HTTPConfig struct {
	Name            string            `json:"name"`
	Type            string            `json:"type,omitempty"` // "http" (default)
	PoolID          string            `json:"pool_id"`
	URL             string            `json:"url"`
	Path            string            `json:"path,omitempty"`   // local OpenSpec project path (type=openspec)
	Method          string            `json:"method,omitempty"` // GET (default) or POST
	Body            json.RawMessage   `json:"body,omitempty"`   // JSON request body for POST (linear gets a default GraphQL query)
	Headers         map[string]string `json:"headers,omitempty"`
	IntervalSeconds int               `json:"interval_seconds,omitempty"`
	TimeoutSeconds  int               `json:"timeout_seconds,omitempty"`
	TasksPath       string            `json:"tasks_path,omitempty"`
	Source          string            `json:"source,omitempty"`
	FieldMap        map[string]string `json:"field_map,omitempty"`
	Defaults        map[string]any    `json:"defaults,omitempty"`
	Enabled         *bool             `json:"enabled,omitempty"`
}

func (c HTTPConfig) enabled() bool { return c.Enabled == nil || *c.Enabled }

// normalize applies defaults and returns a validated copy.
func (c HTTPConfig) normalize() (HTTPConfig, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Type == "" {
		c.Type = "http"
	}
	c.Type = strings.ToLower(strings.TrimSpace(c.Type))
	if !supportedAdapterType(c.Type) {
		return c, fmt.Errorf("adapter %q: unsupported type %q (supported: http, github, jira, linear, sentry, openspec)", c.Name, c.Type)
	}
	if !sourceNameRe.MatchString(c.Name) {
		return c, fmt.Errorf("adapter name %q: must match %s", c.Name, sourceNameRe.String())
	}
	c.PoolID = strings.TrimSpace(c.PoolID)
	if c.PoolID == "" {
		return c, fmt.Errorf("adapter %q: pool_id is required", c.Name)
	}
	if c.Type == "openspec" {
		c.Path = strings.TrimSpace(c.Path)
		if c.Path == "" {
			return c, fmt.Errorf("adapter %q: path is required for openspec adapter", c.Name)
		}
		if m := strings.ToUpper(strings.TrimSpace(c.Method)); m != "" && m != "GET" {
			return c, fmt.Errorf("adapter %q: method must be GET for openspec adapter", c.Name)
		}
		c.Method = "GET"
		c.Body = nil
		c.URL = strings.TrimSpace(c.URL)
	} else {
		c.Path = strings.TrimSpace(c.Path)
		if c.Path != "" {
			return c, fmt.Errorf("adapter %q: path is only supported for type openspec", c.Name)
		}
		c.URL = strings.TrimSpace(c.URL)
		u, err := url.Parse(c.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, fmt.Errorf("adapter %q: url must be an absolute http(s) URL", c.Name)
		}
		if c.Method == "" {
			if c.Type == "linear" {
				c.Method = "POST"
			} else {
				c.Method = "GET"
			}
		}
		c.Method = strings.ToUpper(strings.TrimSpace(c.Method))
		if c.Method != "GET" && c.Method != "POST" {
			return c, fmt.Errorf("adapter %q: method must be GET or POST", c.Name)
		}
		c.Body = bytes.TrimSpace(c.Body)
		if len(c.Body) > 64<<10 {
			return c, fmt.Errorf("adapter %q: body exceeds 65536 bytes", c.Name)
		}
		if c.Method == "GET" && len(c.Body) > 0 {
			return c, fmt.Errorf("adapter %q: body is only allowed with method POST", c.Name)
		}
		if c.Type == "linear" && len(c.Body) == 0 {
			c.Body = json.RawMessage(linearIssuesQuery)
		}
		if c.Method == "POST" && len(c.Body) == 0 {
			return c, fmt.Errorf("adapter %q: POST requires a body", c.Name)
		}
		if len(c.Body) > 0 && !json.Valid(c.Body) {
			return c, fmt.Errorf("adapter %q: body must be valid JSON", c.Name)
		}
	}
	if c.Source == "" {
		if c.Type == "http" {
			c.Source = c.Name
		} else {
			c.Source = c.Type
		}
	}
	if !sourceNameRe.MatchString(c.Source) {
		return c, fmt.Errorf("adapter %q: source must match %s", c.Name, sourceNameRe.String())
	}
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 30
	}
	if c.IntervalSeconds < 1 || c.IntervalSeconds > 86400 {
		return c, fmt.Errorf("adapter %q: interval_seconds must be between 1 and 86400", c.Name)
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 10
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 300 {
		return c, fmt.Errorf("adapter %q: timeout_seconds must be between 1 and 300", c.Name)
	}
	if c.TasksPath == "" {
		switch c.Type {
		case "github", "sentry":
			c.TasksPath = "."
		case "jira":
			c.TasksPath = "issues"
		case "linear":
			c.TasksPath = "data.issues.nodes"
		default:
			c.TasksPath = "tasks"
		}
	}
	for field, path := range c.FieldMap {
		if strings.TrimSpace(field) == "" || strings.TrimSpace(path) == "" {
			return c, fmt.Errorf("adapter %q: field_map entries must have non-empty field and path", c.Name)
		}
	}
	return c, nil
}

// LoadConfig reads adapter configuration from inline JSON or a file path.
// Inline JSON wins when both are provided.
func LoadConfig(file, inline string) (Config, error) {
	var raw []byte
	switch {
	case strings.TrimSpace(inline) != "":
		raw = []byte(inline)
	case strings.TrimSpace(file) != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return Config{}, fmt.Errorf("read adapters file: %w", err)
		}
		raw = b
	default:
		return Config{}, nil
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse adapters config: %w", err)
	}
	return NormalizeConfig(cfg)
}

// NormalizeConfig validates names/uniqueness and applies defaults to every
// adapter entry.
func NormalizeConfig(cfg Config) (Config, error) {
	out := Config{Adapters: make([]HTTPConfig, 0, len(cfg.Adapters))}
	seen := map[string]bool{}
	for _, entry := range cfg.Adapters {
		n, err := entry.normalize()
		if err != nil {
			return Config{}, err
		}
		if seen[n.Name] {
			return Config{}, fmt.Errorf("duplicate adapter name %q", n.Name)
		}
		seen[n.Name] = true
		out.Adapters = append(out.Adapters, n)
	}
	return out, nil
}
