package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOpenSpecFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	changeDir := filepath.Join(root, "openspec", "changes", "add-login")
	if err := os.MkdirAll(changeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	proposal := "# Change: add-login\n\nAdd a login form and validate empty passwords.\n"
	tasks := `# Add login

## 1. Setup
- [ ] 1.1 Add login form
- [x] 1.2 Done already
- [ ] 1.3 Wire validation

## 2. Tests
- [ ] Add tests for empty password
`
	if err := os.WriteFile(filepath.Join(changeDir, "proposal.md"), []byte(proposal), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(changeDir, "tasks.md"), []byte(tasks), 0o644); err != nil {
		t.Fatal(err)
	}
	// Archive must be ignored.
	archive := filepath.Join(root, "openspec", "changes", "archive", "old-change")
	if err := os.MkdirAll(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(archive, "tasks.md"), []byte("- [ ] 1.1 Archived task\n"), 0o644)
	return root
}

func TestOpenSpecCollectTasksAndNormalize(t *testing.T) {
	root := writeOpenSpecFixture(t)
	items, err := collectOpenSpecTasks(root)
	if err != nil {
		t.Fatalf("collect root: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 open tasks, got %d: %+v", len(items), items)
	}
	byID := map[string]map[string]any{}
	for _, it := range items {
		byID[it["external_id"].(string)] = it
	}
	if _, ok := byID["add-login:1.2"]; ok {
		t.Fatal("checked task 1.2 must be skipped")
	}
	t1 := byID["add-login:1.1"]
	if t1 == nil || t1["title"] != "Add login form" {
		t.Fatalf("task 1.1=%v", t1)
	}
	goal := t1["goal"].(string)
	if !strings.Contains(goal, "OpenSpec change: add-login") || !strings.Contains(goal, "Section: 1. Setup") ||
		!strings.Contains(goal, "Add login form") || !strings.Contains(goal, "Add a login form and validate empty passwords") {
		t.Fatalf("goal=%q", goal)
	}
	meta := t1["metadata"].(map[string]any)
	if meta["openspec_change"] != "add-login" || meta["openspec_task"] != "1.1" || meta["openspec_section"] != "1. Setup" ||
		meta["openspec_file"] != "add-login/tasks.md" {
		t.Fatalf("metadata=%v", meta)
	}
	var lineTask map[string]any
	for _, it := range items {
		if it["title"] == "Add tests for empty password" {
			lineTask = it
		}
	}
	if lineTask == nil || !strings.HasPrefix(lineTask["external_id"].(string), "add-login:line") {
		t.Fatalf("unnumbered task=%v", lineTask)
	}
	// Passing the openspec directory itself (containing changes/) also works.
	if items2, err := collectOpenSpecTasks(filepath.Join(root, "openspec")); err != nil || len(items2) != 3 {
		t.Fatalf("collect openspec dir: len=%d err=%v", len(items2), err)
	}
	if _, err := collectOpenSpecTasks(filepath.Join(root, "missing")); err == nil {
		t.Fatal("expected error for missing project path")
	}

	cfg, err := (HTTPConfig{Name: "os", Type: "openspec", PoolID: "p", Path: " /tmp/project ", Source: "openspec"}).normalize()
	if err != nil || cfg.Type != "openspec" || cfg.Path != "/tmp/project" || cfg.Method != "GET" || cfg.Source != "openspec" {
		t.Fatalf("normalize openspec=%+v err=%v", cfg, err)
	}
	if _, err := (HTTPConfig{Name: "os", Type: "openspec", PoolID: "p"}).normalize(); err == nil {
		t.Fatal("expected path validation error")
	}
	if _, err := (HTTPConfig{Name: "x", Type: "http", PoolID: "p", URL: "http://example.com", Path: "/tmp/x"}).normalize(); err == nil {
		t.Fatal("expected path-only-for-openspec error")
	}
	files := openSpecFilesInText("Add login in `src/auth.js` and ./src/common/util.ts; ignore https://example.com/a.ts and plain text")
	if len(files) != 2 || files[0] != "src/auth.js" || files[1] != "src/common/util.ts" {
		t.Fatalf("extracted files=%v", files)
	}
}
