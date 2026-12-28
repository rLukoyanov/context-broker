package codegraph

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeRepoFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func artifactFor(ref string) ArtifactInfo {
	return ArtifactInfo{ID: "art_" + filepath.Base(ref), Ref: ref, CurrentVersion: "v1", SizeTokens: 100}
}

func TestBuildImportsTestLinksAndProfile(t *testing.T) {
	root := t.TempDir()
	writeRepoFile(t, root, "go.mod", "module example.com/shop\n\ngo 1.22\n")
	writeRepoFile(t, root, "pkg/foo.go", "package pkg\n\nimport \"example.com/shop/pkg/bar\"\n\nfunc Foo() int { return bar.Bar() }\n")
	writeRepoFile(t, root, "pkg/foo_test.go", "package pkg\n\n// tests for foo\n")
	writeRepoFile(t, root, "pkg/bar/bar.go", "package bar\n\nfunc Bar() int { return 1 }\n")
	writeRepoFile(t, root, "pkg/bar/bar_test.go", "package bar\n\n// tests for bar\n")
	writeRepoFile(t, root, "pkg/unrelated.go", "package pkg\n\nfunc Unrelated() {}\n")
	writeRepoFile(t, root, "web/app.ts", "import { util } from \"./util\";\nexport const app = util();\n")
	writeRepoFile(t, root, "web/util.ts", "export function util() { return 1; }\n")
	writeRepoFile(t, root, "web/app.test.ts", "import { app } from \"./app\";\nvoid app;\n")
	writeRepoFile(t, root, "py/service.py", "from .pkg.mod import thing\n\ndef run():\n    return thing\n")
	writeRepoFile(t, root, "py/pkg/__init__.py", "")
	writeRepoFile(t, root, "py/pkg/mod.py", "thing = 1\n")
	writeRepoFile(t, root, "py/test_service.py", "from service import run\n")

	graph, err := Build(Options{Root: root, RepoRef: "repo://proj"})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if graph.RepoRef != "repo://proj/" {
		t.Fatalf("repo_ref=%q, want trailing slash", graph.RepoRef)
	}
	if graph.Stats.Files != 12 {
		t.Fatalf("files=%d, want 12", graph.Stats.Files)
	}
	if graph.Stats.GitUsed {
		t.Fatal("git should not be used when include_git=false")
	}
	hasEdge := func(from, to, kind string) bool {
		for _, e := range graph.Edges {
			if e.FromRef == from && e.ToRef == to && e.Kind == kind {
				return true
			}
		}
		return false
	}
	const r = "repo://proj/"
	wantEdges := [][3]string{
		{r + "pkg/foo.go", r + "pkg/bar/bar.go", "imports"},
		{r + "web/app.ts", r + "web/util.ts", "imports"},
		{r + "py/service.py", r + "py/pkg/mod.py", "imports"},
		{r + "pkg/foo_test.go", r + "pkg/foo.go", "test_of"},
		{r + "pkg/bar/bar_test.go", r + "pkg/bar/bar.go", "test_of"},
		{r + "web/app.test.ts", r + "web/app.ts", "test_of"},
		{r + "py/test_service.py", r + "py/service.py", "test_of"},
	}
	for _, w := range wantEdges {
		if !hasEdge(w[0], w[1], w[2]) {
			t.Errorf("missing edge %s -[%s]-> %s", w[0], w[2], w[1])
		}
	}

	refs := []string{
		"pkg/foo.go", "pkg/foo_test.go", "pkg/bar/bar.go", "pkg/bar/bar_test.go", "pkg/unrelated.go",
		"web/app.ts", "web/util.ts", "web/app.test.ts",
		"py/service.py", "py/pkg/mod.py", "py/pkg/__init__.py", "py/test_service.py",
	}
	artifacts := make([]ArtifactInfo, 0, len(refs))
	for _, rel := range refs {
		artifacts = append(artifacts, artifactFor(r+rel))
	}

	// Write-scope seed expands to tests, imported dependencies, and depth-2
	// tests of those dependencies.
	res := Profile(artifacts, graph.Edges, ProfileOptions{
		Text: "Fix foo.go bug", WriteScope: []string{r + "pkg/foo.go"}, MaxNeeds: 12,
	})
	if len(res.Seeds) != 1 || res.Seeds[0] != r+"pkg/foo.go" {
		t.Fatalf("seeds=%v", res.Seeds)
	}
	byRef := map[string]int{}
	for i, n := range res.Needs {
		byRef[n.Ref] = i
	}
	findNeed := func(ref string) (needIndex int, ok bool) {
		i, ok := byRef[ref]
		if !ok {
			return -1, false
		}
		return i, true
	}
	fooIdx, ok := findNeed(r + "pkg/foo.go")
	if !ok {
		t.Fatalf("missing seed need: %+v", res.Needs)
	}
	fooNeed := res.Needs[fooIdx]
	if fooNeed.Necessity != "must" || fooNeed.Operation != "edit" || fooNeed.Confidence != 1 ||
		fooNeed.Version != "v1" || fooNeed.ArtifactID == "" || fooNeed.Reason == "" {
		t.Fatalf("foo seed need=%+v", fooNeed)
	}
	if fooIdx != 0 {
		t.Fatalf("seed should sort first, got index %d", fooIdx)
	}
	testNeed := res.Needs[byRef[r+"pkg/foo_test.go"]]
	if testNeed.Necessity != "should" || testNeed.Operation != "read" || testNeed.Confidence != 0.9 {
		t.Fatalf("foo_test need=%+v", testNeed)
	}
	barNeed := res.Needs[byRef[r+"pkg/bar/bar.go"]]
	if barNeed.Necessity != "should" || barNeed.Confidence != 0.595 {
		t.Fatalf("bar need=%+v", barNeed)
	}
	barTestNeed, ok := findNeed(r + "pkg/bar/bar_test.go")
	if !ok || res.Needs[barTestNeed].Necessity != "should" || res.Needs[barTestNeed].Confidence != 0.54 {
		t.Fatalf("bar_test depth-2 need=%+v ok=%v", res.Needs, ok)
	}
	if _, ok := findNeed(r + "pkg/unrelated.go"); ok {
		t.Fatal("unrelated artifact must not be profiled")
	}

	// Text matching seeds a read need; external symbol edges are included.
	extraEdges := append(append([]Edge(nil), graph.Edges...), Edge{
		FromRef: r + "web/app.ts", ToRef: r + "pkg/unrelated.go", Kind: "symbol", Weight: 1, Confidence: 0.9,
	})
	webRes := Profile(artifacts, extraEdges, ProfileOptions{Text: "Please update `web/app.ts` to use util", MaxNeeds: 10})
	if len(webRes.Seeds) != 1 || webRes.Seeds[0] != r+"web/app.ts" {
		t.Fatalf("web seeds=%v", webRes.Seeds)
	}
	webByRef := map[string]int{}
	for i, n := range webRes.Needs {
		webByRef[n.Ref] = i
	}
	webSeed := webRes.Needs[webByRef[r+"web/app.ts"]]
	if webSeed.Necessity != "must" || webSeed.Operation != "read" || webSeed.Confidence != 1 {
		t.Fatalf("web seed=%+v", webSeed)
	}
	if util, ok := webByRef[r+"web/util.ts"]; !ok || webRes.Needs[util].Necessity != "should" || webRes.Needs[util].Confidence != 0.638 {
		t.Fatalf("web util need missing/wrong: %+v", webRes.Needs)
	}
	if test, ok := webByRef[r+"web/app.test.ts"]; !ok || webRes.Needs[test].Confidence != 0.9 {
		t.Fatalf("web test need missing/wrong: %+v", webRes.Needs)
	}
	if sym, ok := webByRef[r+"pkg/unrelated.go"]; !ok || webRes.Needs[sym].Necessity != "should" || webRes.Needs[sym].Confidence != 0.72 ||
		webRes.Needs[sym].Reason == "" {
		t.Fatalf("symbol edge need missing/wrong: %+v", webRes.Needs)
	}

	// Prefix write scope seeds every artifact in the directory.
	prefixRes := Profile(artifacts, graph.Edges, ProfileOptions{WriteScope: []string{r + "py/"}, MaxNeeds: 20})
	if len(prefixRes.Seeds) != 4 {
		t.Fatalf("prefix seeds=%v, want 4 python files", prefixRes.Seeds)
	}
	for _, n := range prefixRes.Needs {
		if n.Operation == "edit" && n.Necessity != "must" {
			t.Fatalf("prefix seed need=%+v", n)
		}
	}

	// min_confidence and max_needs filtering.
	strict := Profile(artifacts, graph.Edges, ProfileOptions{WriteScope: []string{r + "pkg/foo.go"}, MinConfidence: 0.8})
	if len(strict.Needs) != 2 || strict.Needs[0].Ref != r+"pkg/foo.go" || strict.Needs[1].Ref != r+"pkg/foo_test.go" {
		t.Fatalf("strict profile=%+v", strict.Needs)
	}
	limited := Profile(artifacts, graph.Edges, ProfileOptions{WriteScope: []string{r + "pkg/foo.go"}, MaxNeeds: 1})
	if len(limited.Needs) != 1 || limited.Needs[0].Ref != r+"pkg/foo.go" {
		t.Fatalf("limited profile=%+v", limited.Needs)
	}
}

func TestGitCoChangeEdges(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "codegraph-test@example.com")
	git("config", "user.name", "Codegraph Test")
	commit := func(msg string) {
		git("add", "-A")
		git("commit", "-q", "-m", msg)
	}
	writeRepoFile(t, root, "a.go", "package p\nfunc A() {}\n")
	writeRepoFile(t, root, "b.go", "package p\nfunc B() {}\n")
	commit("add a and b")
	writeRepoFile(t, root, "a.go", "package p\nfunc A() int { return 1 }\n")
	writeRepoFile(t, root, "b.go", "package p\nfunc B() int { return 2 }\n")
	commit("change a and b together")
	writeRepoFile(t, root, "c.go", "package p\nfunc C() {}\n")
	commit("add c alone")

	graph, err := Build(Options{Root: root, RepoRef: "repo://co/", IncludeGit: true})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !graph.Stats.GitUsed || graph.Stats.CoChangeEdges < 1 {
		t.Fatalf("git stats=%+v", graph.Stats)
	}
	var ab *Edge
	for i := range graph.Edges {
		e := &graph.Edges[i]
		if e.Kind != "co_change" {
			continue
		}
		if (e.FromRef == "repo://co/a.go" && e.ToRef == "repo://co/b.go") || (e.FromRef == "repo://co/b.go" && e.ToRef == "repo://co/a.go") {
			ab = e
		}
		if (e.FromRef == "repo://co/a.go" && e.ToRef == "repo://co/c.go") || (e.FromRef == "repo://co/c.go" && e.ToRef == "repo://co/a.go") {
			t.Fatalf("a and c never changed together: %+v", e)
		}
	}
	if ab == nil {
		t.Fatalf("missing co_change edge a-b: %+v", graph.Edges)
	}
	if ab.Weight != 2 || ab.Confidence != 1 {
		t.Fatalf("co_change a-b=%+v, want weight 2 confidence 1", ab)
	}
	if ab.FromRef > ab.ToRef {
		t.Fatalf("co_change edge should be canonicalized: %+v", ab)
	}
}
