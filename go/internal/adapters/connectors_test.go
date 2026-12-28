package adapters

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeConnectorDefaultsAndValidation(t *testing.T) {
	cases := []struct {
		in         HTTPConfig
		wantMethod string
		wantSource string
		wantPath   string
	}{
		{HTTPConfig{Name: "gh", Type: "github", PoolID: "p", URL: "https://api.github.com/repos/acme/shop/issues"}, "GET", "github", "."},
		{HTTPConfig{Name: "jira", Type: "jira", PoolID: "p", URL: "https://acme.atlassian.net/rest/api/3/search"}, "GET", "jira", "issues"},
		{HTTPConfig{Name: "linear", Type: "linear", PoolID: "p", URL: "https://api.linear.app/graphql"}, "POST", "linear", "data.issues.nodes"},
		{HTTPConfig{Name: "sentry", Type: "sentry", PoolID: "p", URL: "https://sentry.io/api/0/projects/acme/shop/issues/"}, "GET", "sentry", "."},
	}
	for _, tc := range cases {
		cfg, err := NormalizeConfig(Config{Adapters: []HTTPConfig{tc.in}})
		if err != nil {
			t.Fatalf("%s normalize: %v", tc.in.Type, err)
		}
		a := cfg.Adapters[0]
		if a.Method != tc.wantMethod || a.Source != tc.wantSource || a.TasksPath != tc.wantPath {
			t.Fatalf("%s defaults=%+v", tc.in.Type, a)
		}
		if a.Type == "linear" && !strings.Contains(string(a.Body), "issues(first: 50)") {
			t.Fatalf("linear default body=%s", string(a.Body))
		}
	}
	// Explicit source/tasks_path/method override connector defaults; custom
	// POST body is accepted for generic HTTP adapters.
	custom, err := NormalizeConfig(Config{Adapters: []HTTPConfig{{
		Name: "linear-custom", Type: "linear", PoolID: "p", URL: "https://api.linear.app/graphql",
		Source: "lin", TasksPath: "data.team.issues.nodes", Body: json.RawMessage(`{"query":"{ issues { nodes { id identifier title } } }"}`),
	}}})
	if err != nil || custom.Adapters[0].Source != "lin" || custom.Adapters[0].TasksPath != "data.team.issues.nodes" ||
		custom.Adapters[0].Method != "POST" || !strings.Contains(string(custom.Adapters[0].Body), "issues { nodes") {
		t.Fatalf("custom linear=%+v err=%v", custom.Adapters, err)
	}
	postHTTP, err := NormalizeConfig(Config{Adapters: []HTTPConfig{{
		Name: "poller", Type: "http", PoolID: "p", URL: "https://example.com/graphql",
		Method: "POST", Body: json.RawMessage(`{"query":"{}"}`),
	}}})
	if err != nil || postHTTP.Adapters[0].Method != "POST" || postHTTP.Adapters[0].Source != "poller" {
		t.Fatalf("http POST normalize: %+v err=%v", postHTTP.Adapters, err)
	}
}

func TestConnectorMapItemShapes(t *testing.T) {
	newPoller := func(t *testing.T, c HTTPConfig) *HTTPPoller {
		t.Helper()
		n, err := c.normalize()
		if err != nil {
			t.Fatalf("normalize %s: %v", c.Type, err)
		}
		return &HTTPPoller{cfg: n}
	}

	gh := newPoller(t, HTTPConfig{
		Name: "gh", Type: "github", PoolID: "pool_1", URL: "https://api.github.com/repos/acme/shop/issues",
		Defaults: map[string]any{"capabilities": []any{"testing"}},
	})
	ghIn, err := gh.mapItem(map[string]any{
		"number": float64(42), "title": "Fix login bug", "body": "Login fails on empty password",
		"html_url":       "https://github.com/acme/shop/issues/42",
		"repository_url": "https://api.github.com/repos/acme/shop",
		"state":          "open",
		"labels":         []any{map[string]any{"name": "bug"}, map[string]any{"name": "p1"}},
		"user":           map[string]any{"login": "alice"},
		"pull_request":   nil,
	})
	if err != nil {
		t.Fatalf("github map: %v", err)
	}
	if ghIn.Source != "github" || ghIn.PoolID != "pool_1" || ghIn.ExternalID != "acme/shop#42" ||
		ghIn.Title != "Fix login bug" || ghIn.Goal == nil || *ghIn.Goal != "Login fails on empty password" ||
		ghIn.ExternalURL != "https://github.com/acme/shop/issues/42" ||
		ghIn.Metadata["repository"] != "acme/shop" || ghIn.Metadata["author"] != "alice" ||
		len(ghIn.Capabilities) != 1 || ghIn.Capabilities[0] != "testing" {
		t.Fatalf("github input=%+v", ghIn)
	}
	if !gh.skipItem(map[string]any{"number": float64(1), "pull_request": map[string]any{"url": "x"}}) {
		t.Fatal("github pull_request should be skipped")
	}
	if gh.skipItem(map[string]any{"number": float64(1), "pull_request": nil}) {
		t.Fatal("plain issue must not be skipped")
	}

	jira := newPoller(t, HTTPConfig{
		Name: "jira", Type: "jira", PoolID: "pool_1", URL: "https://acme.atlassian.net/rest/api/3/search",
	})
	jiraIn, err := jira.mapItem(map[string]any{
		"id": "10001", "key": "ENG-123", "self": "https://acme.atlassian.net/rest/api/3/issue/10001",
		"fields": map[string]any{
			"summary": "Implement billing retry",
			"description": map[string]any{
				"type": "doc", "version": float64(1),
				"content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Retry failed payments"}}}},
			},
			"labels":    []any{"billing", "backend"},
			"priority":  map[string]any{"name": "High"},
			"status":    map[string]any{"name": "To Do"},
			"issuetype": map[string]any{"name": "Story"},
			"project":   map[string]any{"key": "ENG"},
		},
	})
	if err != nil {
		t.Fatalf("jira map: %v", err)
	}
	if jiraIn.Source != "jira" || jiraIn.ExternalID != "ENG-123" || jiraIn.Title != "Implement billing retry" ||
		jiraIn.Goal == nil || *jiraIn.Goal != "Retry failed payments" ||
		jiraIn.ExternalURL != "https://acme.atlassian.net/browse/ENG-123" ||
		jiraIn.Priority == nil || *jiraIn.Priority != 70 ||
		jiraIn.Metadata["status"] != "To Do" || jiraIn.Metadata["project"] != "ENG" {
		t.Fatalf("jira input=%+v goal=%v", jiraIn, jiraIn.Goal)
	}

	linear := newPoller(t, HTTPConfig{
		Name: "linear", Type: "linear", PoolID: "pool_1", URL: "https://api.linear.app/graphql",
	})
	linIn, err := linear.mapItem(map[string]any{
		"id": "uuid-1", "identifier": "ENG-77", "title": "Add metrics", "description": "Expose CVT",
		"url": "https://linear.app/acme/issue/ENG-77/add-metrics", "priority": float64(2),
		"state":  map[string]any{"name": "In Progress"},
		"labels": map[string]any{"nodes": []any{map[string]any{"name": "observability"}}},
		"team":   map[string]any{"key": "ENG"},
	})
	if err != nil {
		t.Fatalf("linear map: %v", err)
	}
	if linIn.Source != "linear" || linIn.ExternalID != "ENG-77" || linIn.Title != "Add metrics" ||
		linIn.Goal == nil || *linIn.Goal != "Expose CVT" || linIn.Priority == nil || *linIn.Priority != 80 ||
		linIn.Metadata["team"] != "ENG" || linIn.Metadata["state"] != "In Progress" {
		t.Fatalf("linear input=%+v", linIn)
	}

	sentry := newPoller(t, HTTPConfig{
		Name: "sentry", Type: "sentry", PoolID: "pool_1", URL: "https://sentry.io/api/0/projects/acme/shop/issues/",
	})
	sentryIn, err := sentry.mapItem(map[string]any{
		"id": "998", "shortId": "SHOP-1A", "title": "TypeError: cannot read property x",
		"culprit": "app/login.js in handleLogin", "level": "error", "status": "unresolved", "count": "57",
		"permalink": "https://sentry.io/organizations/acme/issues/998/",
		"metadata":  map[string]any{"value": "Cannot read property 'x' of undefined"},
		"project":   map[string]any{"slug": "shop"},
		"firstSeen": "2026-12-01T10:00:00Z",
		"lastSeen":  "2026-12-28T09:00:00Z",
	})
	if err != nil {
		t.Fatalf("sentry map: %v", err)
	}
	if sentryIn.Source != "sentry" || sentryIn.ExternalID != "SHOP-1A" || sentryIn.Title == "" ||
		sentryIn.Goal == nil || !strings.Contains(*sentryIn.Goal, "handleLogin") || !strings.Contains(*sentryIn.Goal, "undefined") ||
		sentryIn.ExternalURL != "https://sentry.io/organizations/acme/issues/998/" ||
		sentryIn.Priority == nil || *sentryIn.Priority != 75 ||
		sentryIn.Metadata["level"] != "error" || sentryIn.Metadata["count"] != "57" {
		t.Fatalf("sentry input=%+v", sentryIn)
	}
}

func TestConnectorFetchUsesProviderPathMethodAndBody(t *testing.T) {
	var sawAuth, sawMethod, sawContentType, sawBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		sawMethod = r.Method
		sawContentType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		sawBody = string(raw)
		switch r.URL.Path {
		case "/issues":
			_, _ = w.Write([]byte(`[{"number":1,"title":"GH issue","html_url":"https://github.com/acme/shop/issues/1","repository_url":"https://api.github.com/repos/acme/shop"},{"number":2,"title":"PR","pull_request":{"url":"x"}}]`))
		case "/jira":
			_, _ = w.Write([]byte(`{"issues":[{"key":"ENG-1","fields":{"summary":"Jira issue"}}]}`))
		case "/graphql":
			_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[{"id":"u1","identifier":"ENG-2","title":"Linear issue"}]}}}`))
		case "/sentry":
			_, _ = w.Write([]byte(`[{"id":"s1","shortId":"SHOP-1","title":"Sentry crash","level":"error"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// GitHub: bare array at tasks_path ".".
	ghCfg, err := HTTPConfig{Name: "gh", Type: "github", PoolID: "p", URL: srv.URL + "/issues", Headers: map[string]string{"Authorization": "Bearer tok"}}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	gh := &HTTPPoller{cfg: ghCfg, client: srv.Client()}
	items, err := gh.fetch(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatalf("github fetch=%v len=%d", err, len(items))
	}
	if sawMethod != "GET" || sawAuth != "Bearer tok" || sawBody != "" {
		t.Fatalf("github request method=%s auth=%q body=%q", sawMethod, sawAuth, sawBody)
	}

	// Jira: tasks_path defaults to "issues".
	jiraCfg, err := HTTPConfig{Name: "jira", Type: "jira", PoolID: "p", URL: srv.URL + "/jira"}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	jira := &HTTPPoller{cfg: jiraCfg, client: srv.Client()}
	if items, err := jira.fetch(t.Context()); err != nil || len(items) != 1 {
		t.Fatalf("jira fetch=%v len=%d", err, len(items))
	}

	// Linear: POST default GraphQL query, tasks_path data.issues.nodes.
	linCfg, err := HTTPConfig{Name: "linear", Type: "linear", PoolID: "p", URL: srv.URL + "/graphql", Headers: map[string]string{"Authorization": "lin_api_key"}}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	lin := &HTTPPoller{cfg: linCfg, client: srv.Client()}
	if items, err := lin.fetch(t.Context()); err != nil || len(items) != 1 {
		t.Fatalf("linear fetch=%v len=%d", err, len(items))
	}
	if sawMethod != "POST" || sawContentType != "application/json" || !strings.Contains(sawBody, "issues(first: 50)") || sawAuth != "lin_api_key" {
		t.Fatalf("linear request method=%s ct=%q auth=%q body=%q", sawMethod, sawContentType, sawAuth, sawBody)
	}

	// Sentry: bare array at tasks_path ".".
	sentryCfg, err := HTTPConfig{Name: "sentry", Type: "sentry", PoolID: "p", URL: srv.URL + "/sentry"}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	sentry := &HTTPPoller{cfg: sentryCfg, client: srv.Client()}
	if items, err := sentry.fetch(t.Context()); err != nil || len(items) != 1 {
		t.Fatalf("sentry fetch=%v len=%d", err, len(items))
	}
}
