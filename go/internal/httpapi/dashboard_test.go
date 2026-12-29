package httpapi_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDashboardServesReadOnlyPage(t *testing.T) {
	res, err := http.Get(testServer.URL + "/dashboard")
	if err != nil {
		t.Fatalf("GET /dashboard: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	html := string(body)
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("dashboard status=%d content-type=%q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("missing/weak CSP: %q", csp)
	}
	for _, want := range []string{
		"Context Broker — Dashboard", "Сэкономлено токенов", "/v1/metrics/savings", "/v1/metrics/summary",
		"/v1/adapters/pull", "Добавить адаптер", "OpenSpec (локальные tasks.md)", "Путь к проекту OpenSpec",
		"Authorization", "sessionStorage",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("dashboard HTML missing %q", want)
		}
	}
	// The dashboard focuses on tokens saved and no longer renders the
	// context/baseline comparison tables.
	for _, notWant := range []string{"/v1/metrics/experiments", "context / baseline", "shadow agreement"} {
		if strings.Contains(html, notWant) {
			t.Fatalf("dashboard HTML should not contain %q", notWant)
		}
	}
	// The server must not inject the admin token into the page.
	if testAdmin != "" && strings.Contains(html, testAdmin) {
		t.Fatal("dashboard HTML must not contain the admin token")
	}
	res2, err := http.Get(testServer.URL + "/dashboard/")
	if err != nil || res2.StatusCode != 200 {
		t.Fatalf("GET /dashboard/ status=%v err=%v", res2.StatusCode, err)
	}
	res2.Body.Close()
	resPost, err := http.Post(testServer.URL+"/dashboard", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("POST /dashboard: %v", err)
	}
	resPost.Body.Close()
	if resPost.StatusCode != http.StatusMethodNotAllowed && resPost.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /dashboard status=%d, want 404/405 (read-only route)", resPost.StatusCode)
	}
}
