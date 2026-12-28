package service

import "testing"

func TestDeriveArtifactRef(t *testing.T) {
	cases := []struct {
		filePath, repoRoot, repoRef, want string
	}{
		{"/workspace/shop/foo.go", "/workspace/shop", "repo://shop/", "repo://shop/foo.go"},
		{"/workspace/shop/pkg/a.go", "/workspace/shop/", "repo://shop", "repo://shop/pkg/a.go"},
		{"/workspace/shop/foo.go", "/workspace/shop/", "repo://shop/", "repo://shop/foo.go"},
		{"repo://shop/foo.go", "/workspace/shop", "repo://shop/", "repo://shop/foo.go"},
		{"foo.go", "/workspace/shop", "repo://shop/", "repo://shop/foo.go"},
		{"/other/repo/foo.go", "/workspace/shop", "repo://shop/", ""},
		{"/workspace/shop", "/workspace/shop", "repo://shop/", ""},
		{"/workspace/shop/foo.go", "", "", ""},
		{"", "/workspace/shop", "repo://shop/", ""},
		{"C:\\repo\\pkg\\a.go", "C:/repo", "repo://shop/", "repo://shop/pkg/a.go"},
	}
	for _, tc := range cases {
		if got := deriveArtifactRef(tc.filePath, tc.repoRoot, tc.repoRef); got != tc.want {
			t.Errorf("deriveArtifactRef(%q, %q, %q) = %q, want %q", tc.filePath, tc.repoRoot, tc.repoRef, got, tc.want)
		}
	}
}

func TestHookAndToolClassification(t *testing.T) {
	if normalizeHookKey("PostToolUse") != "posttooluse" || normalizeHookKey("post_tool_use") != "posttooluse" || normalizeHookKey("post-tool-use") != "posttooluse" {
		t.Fatal("hook names should normalize to the same key")
	}
	seen := []string{"Read", "read_file", "view", "grep", "WebFetch"}
	for _, tool := range seen {
		if got := toolAction(tool); got != "seen" {
			t.Errorf("toolAction(%q)=%q, want seen", tool, got)
		}
	}
	written := []string{"Edit", "Write", "MultiEdit", "apply_patch", "NotebookEdit", "create_file", "delete_file"}
	for _, tool := range written {
		if got := toolAction(tool); got != "written" {
			t.Errorf("toolAction(%q)=%q, want written", tool, got)
		}
	}
	for _, tool := range []string{"Bash", "run_tests", "Task", ""} {
		if got := toolAction(tool); got != "" {
			t.Errorf("toolAction(%q)=%q, want no artifact effect", tool, got)
		}
	}
	if explicitHookAction("edit") != "written" || explicitHookAction("read") != "seen" || explicitHookAction("evicted") != "evicted" || explicitHookAction("bogus") != "" {
		t.Fatal("unexpected explicit action mapping")
	}
}
