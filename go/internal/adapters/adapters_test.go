package adapters

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeConfigDefaultsAndValidation(t *testing.T) {
	cfg := Config{Adapters: []HTTPConfig{{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks"}}}
	norm, err := NormalizeConfig(cfg)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	a := norm.Adapters[0]
	if a.Type != "http" || a.Method != "GET" || a.Source != "tracker" || a.IntervalSeconds != 30 || a.TimeoutSeconds != 10 || a.TasksPath != "tasks" || !a.enabled() {
		t.Fatalf("unexpected defaults: %+v", a)
	}

	badCases := []HTTPConfig{
		{Name: "tracker", PoolID: "", URL: "http://example.com/tasks"},
		{Name: "tracker", PoolID: "pool_1", URL: "ftp://example.com/tasks"},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", Type: "trello"},
		{Name: "bad name", PoolID: "pool_1", URL: "http://example.com/tasks"},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", Method: "POST"},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", Method: "PUT"},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", Method: "POST", Body: []byte("not json")},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", Method: "GET", Body: []byte(`{"q":1}`)},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", IntervalSeconds: -1},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", TimeoutSeconds: 1000},
		{Name: "tracker", PoolID: "pool_1", URL: "http://example.com/tasks", Source: "bad/source"},
	}
	for i, c := range badCases {
		if _, err := NormalizeConfig(Config{Adapters: []HTTPConfig{c}}); err == nil {
			t.Fatalf("case %d: expected validation error for %+v", i, c)
		}
	}
	if _, err := NormalizeConfig(Config{Adapters: []HTTPConfig{
		{Name: "dup", PoolID: "p", URL: "http://example.com/a"},
		{Name: "dup", PoolID: "p", URL: "http://example.com/b"},
	}}); err == nil {
		t.Fatal("expected duplicate adapter name error")
	}
}

func TestLoadConfigInlineAndFile(t *testing.T) {
	inline := `{"adapters":[{"name":"inline","pool_id":"p1","url":"http://example.com/tasks"}]}`
	cfg, err := LoadConfig("", inline)
	if err != nil || len(cfg.Adapters) != 1 || cfg.Adapters[0].Name != "inline" {
		t.Fatalf("load inline: %v %+v", err, cfg)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "adapters.json")
	if err := os.WriteFile(path, []byte(`{"adapters":[{"name":"file","pool_id":"p1","url":"http://example.com/tasks","enabled":false}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfig(path, "")
	if err != nil || len(cfg.Adapters) != 1 || cfg.Adapters[0].Name != "file" || cfg.Adapters[0].enabled() {
		t.Fatalf("load file: %v %+v", err, cfg)
	}
	// Inline wins when both are provided.
	cfg, err = LoadConfig(path, inline)
	if err != nil || cfg.Adapters[0].Name != "inline" {
		t.Fatalf("inline should win: %v %+v", err, cfg)
	}
}

func TestValueAtPath(t *testing.T) {
	root := map[string]any{
		"fields": map[string]any{"summary": "Fix bug", "score": float64(80)},
		"items":  []any{map[string]any{"title": "first"}, map[string]any{"title": "second"}},
	}
	if v, ok := valueAtPath(root, "fields.summary"); !ok || v != "Fix bug" {
		t.Fatalf("fields.summary = %v, %v", v, ok)
	}
	if v, ok := valueAtPath(root, "items.1.title"); !ok || v != "second" {
		t.Fatalf("items.1.title = %v, %v", v, ok)
	}
	if _, ok := valueAtPath(root, "fields.missing"); ok {
		t.Fatal("missing path should not resolve")
	}
	if _, ok := valueAtPath(root, "items.9.title"); ok {
		t.Fatal("out of range index should not resolve")
	}
	if v, ok := valueAtPath(root, ""); !ok || v == nil {
		t.Fatal("empty path should return root")
	}
	if v, ok := valueAtPath(root, "."); !ok || v == nil {
		t.Fatal("dot path should return root")
	}
}

func TestMapItemFieldMapDefaultsAndAutoID(t *testing.T) {
	cfg, err := (HTTPConfig{
		Name: "tracker", PoolID: "pool_target", URL: "http://example.com/feed", Source: "tracker-src",
		Defaults: map[string]any{"priority": float64(40), "value": float64(1), "capabilities": []any{"testing"}},
		FieldMap: map[string]string{
			"external_id": "key", "title": "fields.summary", "goal": "fields.description",
			"priority": "fields.score", "metadata": "meta",
		},
	}).normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	p := &HTTPPoller{cfg: cfg}
	item := map[string]any{
		"key":    "JIRA-1",
		"fields": map[string]any{"summary": "Remote issue", "description": "Do it", "score": float64(80)},
		"meta":   map[string]any{"team": "core"},
		"unused": true,
	}
	in, err := p.mapItem(item)
	if err != nil {
		t.Fatalf("mapItem: %v", err)
	}
	if in.Source != "tracker-src" || in.PoolID != "pool_target" || in.ExternalID != "JIRA-1" ||
		in.Title != "Remote issue" || in.Goal == nil || *in.Goal != "Do it" ||
		in.Priority == nil || *in.Priority != 80 || in.Value == nil || *in.Value != 1 ||
		len(in.Capabilities) != 1 || in.Capabilities[0] != "testing" || in.Metadata["team"] != "core" {
		t.Fatalf("unexpected mapped input: %+v", in)
	}

	// Default priority is used when the mapped field is absent.
	delete(item, "key")
	delete(item, "fields")
	auto1, err := p.mapItem(item)
	if err != nil {
		t.Fatalf("auto id mapItem: %v", err)
	}
	auto2, err := p.mapItem(item)
	if err != nil || auto1.ExternalID == "" || auto1.ExternalID != auto2.ExternalID || auto1.Priority == nil || *auto1.Priority != 40 {
		t.Fatalf("auto id not stable: %v %v (%v)", auto1.ExternalID, auto2.ExternalID, err)
	}
	item["extra"] = "changes hash"
	auto3, _ := p.mapItem(item)
	if auto3.ExternalID == auto1.ExternalID {
		t.Fatalf("different items should get different auto ids: %s", auto1.ExternalID)
	}

	numeric, err := p.mapItem(map[string]any{"key": float64(42), "fields": map[string]any{"summary": "Numeric"}})
	if err != nil || numeric.ExternalID != "42" || numeric.Title != "Numeric" {
		t.Fatalf("numeric external id: %+v err=%v", numeric, err)
	}
	if _, err := p.mapItem([]any{"not", "an", "object"}); err == nil {
		t.Fatal("array item should be rejected")
	}
}
