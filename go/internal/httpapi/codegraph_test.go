package httpapi_test

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCodeGraphBuildEdgesAndAutoProfile(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	root := t.TempDir()
	writeTestFile(t, root, "go.mod", "module example.com/shop\n\ngo 1.22\n")
	writeTestFile(t, root, "pkg/foo.go", "package pkg\n\nimport \"example.com/shop/pkg/bar\"\n\nfunc Foo() int { return bar.Bar() }\n")
	writeTestFile(t, root, "pkg/foo_test.go", "package pkg\n\n// tests for foo\n")
	writeTestFile(t, root, "pkg/bar/bar.go", "package bar\n\nfunc Bar() int { return 1 }\n")
	writeTestFile(t, root, "pkg/bar/bar_test.go", "package bar\n\n// tests for bar\n")
	writeTestFile(t, root, "pkg/unrelated.go", "package pkg\n\nfunc Unrelated() {}\n")

	const r = "repo://proj/"
	foo := api.artifact(r+"pkg/foo.go", "v1", map[string]any{"size_tokens": 1000})
	fooTest := api.artifact(r+"pkg/foo_test.go", "v1", map[string]any{"size_tokens": 800})
	bar := api.artifact(r+"pkg/bar/bar.go", "v1", map[string]any{"size_tokens": 900})
	api.artifact(r+"pkg/bar/bar_test.go", "v1", map[string]any{"size_tokens": 700})
	unrelated := api.artifact(r+"pkg/unrelated.go", "v1", map[string]any{"size_tokens": 500})
	fooID := getStr(getMap(foo["artifact"])["id"])
	fooTestID := getStr(getMap(fooTest["artifact"])["id"])
	barID := getStr(getMap(bar["artifact"])["id"])
	unrelatedID := getStr(getMap(unrelated["artifact"])["id"])
	pool := api.pool(nil)
	poolID := getStr(pool["id"])

	// Build scans local checkout; temp dir is not a git repo, so git is
	// gracefully skipped even when include_git=true.
	build := api.request("POST", "/v1/code-graph/build", reqOpts{Body: map[string]any{
		"root": root, "repo_ref": "repo://proj", "include_git": true,
	}})
	if build.Status != 200 {
		t.Fatalf("build=%d %v", build.Status, build.Body)
	}
	tsOn := getBool(build.Body["tree_sitter"])
	refEdges := 0
	if tsOn {
		refEdges = 1
	}
	wantEdges := 3 + refEdges
	wantFooEdges := 2 + refEdges
	wantSymbols := 0
	if tsOn {
		wantSymbols = 3
	}
	if getStr(build.Body["repo_ref"]) != r || getNum(build.Body["files"]) != 5 ||
		getNum(build.Body["imports"]) != 1 || getNum(build.Body["test_links"]) != 2 ||
		getNum(build.Body["edges"]) != float64(wantEdges) || getBool(build.Body["git_used"]) ||
		getNum(build.Body["co_change_edges"]) != 0 || getNum(build.Body["reference_edges"]) != float64(refEdges) ||
		getNum(build.Body["symbols"]) != float64(wantSymbols) {
		t.Fatalf("build summary=%v (tree_sitter=%v)", build.Body, tsOn)
	}

	edges := api.request("GET", "/v1/code-graph/edges?limit=100", reqOpts{})
	if edges.Status != 200 || getNum(edges.Body["total"]) != float64(wantEdges) || len(getSlice(edges.Body["items"])) != wantEdges {
		t.Fatalf("edges=%d %v", edges.Status, edges.Body)
	}
	counts := getMap(edges.Body["counts"])
	if getNum(counts["imports"]) != 1 || getNum(counts["test_of"]) != 2 || getNum(counts["reference"]) != float64(refEdges) {
		t.Fatalf("edge counts=%v", counts)
	}
	imports := api.request("GET", "/v1/code-graph/edges?kind=imports", reqOpts{})
	if imports.Status != 200 || len(getSlice(imports.Body["items"])) != 1 {
		t.Fatalf("import edges=%d %v", imports.Status, imports.Body)
	}
	if tsOn {
		refs := api.request("GET", "/v1/code-graph/edges?kind=reference", reqOpts{})
		refItems := getSlice(refs.Body["items"])
		if refs.Status != 200 || len(refItems) != 1 {
			t.Fatalf("reference edges=%d %v", refs.Status, refs.Body)
		}
		refEdge := getMap(refItems[0])
		refEv := getMap(refEdge["evidence"])
		if getStr(refEdge["from_ref"]) != r+"pkg/foo.go" || getStr(refEdge["to_ref"]) != r+"pkg/bar/bar.go" ||
			getNum(refEdge["confidence"]) != 0.7 || getNum(refEdge["weight"]) != 1 ||
			getStr(refEv["tool"]) != "tree-sitter" || getStr(refEv["language"]) != "go" ||
			!containsStrSlice(asStringSlice(refEv["symbols"]), "Bar") {
			t.Fatalf("tree-sitter reference edge=%v", refEdge)
		}
	}
	fooEdges := api.request("GET", "/v1/code-graph/edges?ref="+url.QueryEscape(fooIDToRef()), reqOpts{})
	if fooEdges.Status != 200 || len(getSlice(fooEdges.Body["items"])) != wantFooEdges {
		t.Fatalf("edges touching foo.go=%d %v", fooEdges.Status, fooEdges.Body)
	}

	// External LSP/SCIP-like edges are upserted and survive/participate in profiles.
	manual := api.request("POST", "/v1/code-graph/edges", reqOpts{Body: map[string]any{"edges": []any{
		map[string]any{
			"from_ref": r + "pkg/foo.go", "to_ref": r + "pkg/unrelated.go", "kind": "symbol",
			"weight": 2, "confidence": 0.9, "evidence": map[string]any{"tool": "scip"},
		},
		map[string]any{
			"from_ref": r + "pkg/foo.go", "to_ref": r + "pkg/bar/bar.go", "kind": "reference", "confidence": 0.5,
		},
	}}})
	if manual.Status != 200 || getNum(manual.Body["upserted"]) != 2 {
		t.Fatalf("manual edges=%d %v", manual.Status, manual.Body)
	}
	symbolEdges := api.request("GET", "/v1/code-graph/edges?kind=symbol", reqOpts{})
	symbolItems := getSlice(symbolEdges.Body["items"])
	if symbolEdges.Status != 200 || len(symbolItems) != 1 {
		t.Fatalf("symbol edges=%d %v", symbolEdges.Status, symbolEdges.Body)
	}
	sym := getMap(symbolItems[0])
	if getStr(sym["from_ref"]) != r+"pkg/foo.go" || getStr(sym["to_ref"]) != r+"pkg/unrelated.go" ||
		getNum(sym["weight"]) != 2 || getNum(sym["confidence"]) != 0.9 || getStr(getMap(sym["evidence"])["tool"]) != "scip" {
		t.Fatalf("symbol edge=%v", sym)
	}

	// Rebuild replaces built-in edges (including tree-sitter references) but
	// must preserve external edges and not overwrite a manual reference edge.
	rebuild := api.request("POST", "/v1/code-graph/build", reqOpts{Body: map[string]any{
		"root": root, "repo_ref": "repo://proj", "include_git": true,
	}})
	if rebuild.Status != 200 {
		t.Fatalf("rebuild=%d %v", rebuild.Status, rebuild.Body)
	}
	symbolsAfter := api.request("GET", "/v1/code-graph/edges?kind=symbol", reqOpts{})
	symbolItemsAfter := getSlice(symbolsAfter.Body["items"])
	if symbolsAfter.Status != 200 || len(symbolItemsAfter) != 1 ||
		getStr(getMap(getMap(symbolItemsAfter[0])["evidence"])["tool"]) != "scip" {
		t.Fatalf("external symbol edge lost on rebuild: %d %v", symbolsAfter.Status, symbolsAfter.Body)
	}
	refsAfter := api.request("GET", "/v1/code-graph/edges?kind=reference", reqOpts{})
	refItemsAfter := getSlice(refsAfter.Body["items"])
	if refsAfter.Status != 200 || len(refItemsAfter) != 1 {
		t.Fatalf("reference edges after rebuild=%d %v", refsAfter.Status, refsAfter.Body)
	}
	if refEdgeAfter := getMap(refItemsAfter[0]); getNum(refEdgeAfter["confidence"]) != 0.5 {
		t.Fatalf("manual reference edge overwritten on rebuild: %v", refEdgeAfter)
	}

	// auto_profile=true on task creation derives context_needs and write_scope.
	autoTask := api.request("POST", "/v1/tasks", reqOpts{Body: map[string]any{
		"pool_id": poolID, "title": "Fix foo.go bug", "goal": "See foo.go", "priority": 50,
		"capabilities": []any{"testing"}, "write_scope": []any{r + "pkg/foo.go"}, "auto_profile": true,
	}})
	if autoTask.Status != 201 {
		t.Fatalf("auto task=%d %v", autoTask.Status, autoTask.Body)
	}
	if getNum(autoTask.Body["revision"]) != 2 {
		t.Fatalf("auto-profiled task revision=%v, want 2", autoTask.Body["revision"])
	}
	needs := getSlice(autoTask.Body["context_needs"])
	if len(needs) != 5 {
		t.Fatalf("auto profile needs=%v", needs)
	}
	needByRef := map[string]map[string]any{}
	for _, raw := range needs {
		n := getMap(raw)
		needByRef[getStr(n["ref"])] = n
	}
	nFoo := needByRef[r+"pkg/foo.go"]
	if getStr(nFoo["artifact_id"]) != fooID || getStr(nFoo["necessity"]) != "must" ||
		getStr(nFoo["operation"]) != "edit" || getNum(nFoo["confidence"]) != 1 || getStr(nFoo["reason"]) == "" {
		t.Fatalf("foo seed need=%v", nFoo)
	}
	if n := needByRef[r+"pkg/foo_test.go"]; n == nil || getStr(n["artifact_id"]) != fooTestID ||
		getStr(n["necessity"]) != "should" || getNum(n["confidence"]) != 0.9 {
		t.Fatalf("foo_test need=%v", n)
	}
	if n := needByRef[r+"pkg/bar/bar.go"]; n == nil || getStr(n["artifact_id"]) != barID ||
		getStr(n["necessity"]) != "should" || getNum(n["confidence"]) != 0.595 {
		t.Fatalf("bar need=%v", n)
	}
	if n := needByRef[r+"pkg/bar/bar_test.go"]; n == nil || getNum(n["confidence"]) != 0.54 {
		t.Fatalf("bar_test depth-2 need=%v", n)
	}
	if n := needByRef[r+"pkg/unrelated.go"]; n == nil || getStr(n["artifact_id"]) != unrelatedID ||
		getStr(n["necessity"]) != "should" || getNum(n["confidence"]) != 0.72 || getStr(n["reason"]) == "" {
		t.Fatalf("unrelated symbol need=%v", n)
	}
	if scope := asStringSlice(autoTask.Body["write_scope"]); len(scope) != 1 || scope[0] != r+"pkg/foo.go" {
		t.Fatalf("auto task write_scope=%v", autoTask.Body["write_scope"])
	}

	// Preview profile for a manual task: text mentions two seeds, not applied.
	manualTask := api.task(poolID, map[string]any{
		"title": "Fix foo.go and bar.go", "priority": 40, "capabilities": []any{"testing"},
	})
	preview := api.request("POST", "/v1/tasks/"+getStr(manualTask["id"])+"/profile", reqOpts{Body: map[string]any{
		"apply": false, "max_needs": 3,
	}})
	if preview.Status != 200 || getBool(preview.Body["applied"]) {
		t.Fatalf("preview=%d %v", preview.Status, preview.Body)
	}
	seeds := asStringSlice(preview.Body["seeds"])
	if len(seeds) != 2 || !containsStrSlice(seeds, r+"pkg/foo.go") || !containsStrSlice(seeds, r+"pkg/bar/bar.go") {
		t.Fatalf("preview seeds=%v", seeds)
	}
	previewNeeds := getSlice(preview.Body["context_needs"])
	if len(previewNeeds) != 3 || getNum(getMap(previewNeeds[0])["confidence"]) != 1 || getNum(getMap(previewNeeds[1])["confidence"]) != 1 {
		t.Fatalf("preview needs=%v", previewNeeds)
	}
	afterPreview := api.request("GET", "/v1/tasks/"+getStr(manualTask["id"]), reqOpts{})
	if len(getSlice(afterPreview.Body["context_needs"])) != 0 || getNum(afterPreview.Body["revision"]) != 1 {
		t.Fatalf("preview must not modify task: %v", afterPreview.Body)
	}

	// Apply profile with an explicit seed_ref and larger max_needs.
	applied := api.request("POST", "/v1/tasks/"+getStr(manualTask["id"])+"/profile", reqOpts{Body: map[string]any{
		"apply": true, "seed_refs": []any{r + "pkg/unrelated.go"}, "max_needs": 10,
	}})
	if applied.Status != 200 || !getBool(applied.Body["applied"]) {
		t.Fatalf("apply=%d %v", applied.Status, applied.Body)
	}
	if getNum(getMap(applied.Body["task"])["revision"]) != 2 {
		t.Fatalf("applied task revision=%v", getMap(applied.Body["task"])["revision"])
	}
	appliedRefs := map[string]bool{}
	for _, raw := range getSlice(applied.Body["context_needs"]) {
		appliedRefs[getStr(getMap(raw)["ref"])] = true
	}
	if !appliedRefs[r+"pkg/foo.go"] || !appliedRefs[r+"pkg/bar/bar.go"] || !appliedRefs[r+"pkg/unrelated.go"] || !appliedRefs[r+"pkg/foo_test.go"] {
		t.Fatalf("applied refs=%v", appliedRefs)
	}

	// Profiling a leased task is rejected.
	leasedTask := api.task(poolID, map[string]any{"title": "Lease me", "priority": 99, "capabilities": []any{"testing"}})
	token, sid, _ := api.session([]string{poolID}, nil)
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "cg-next-1"})
	if next.Status != 200 || getStr(getMap(next.Body["task"])["id"]) != getStr(leasedTask["id"]) {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	leasedProfile := api.request("POST", "/v1/tasks/"+getStr(leasedTask["id"])+"/profile", reqOpts{Body: map[string]any{"apply": true}})
	if leasedProfile.Status != 409 || errorCode(leasedProfile) != "TASK_LEASED" {
		t.Fatalf("leased profile=%d %v", leasedProfile.Status, leasedProfile.Body)
	}

	// Push adapter tasks can auto-profile too.
	push := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: map[string]any{
		"source": "github", "external_id": "cg-1", "pool_id": poolID, "title": "Adapter fix foo.go",
		"capabilities": []any{"testing"}, "auto_profile": true,
	}})
	if push.Status != 201 || len(getSlice(getMap(push.Body["task"])["context_needs"])) == 0 {
		t.Fatalf("auto-profile adapter task=%d %v", push.Status, push.Body)
	}

	// Validation / authorization.
	badBuild := api.request("POST", "/v1/code-graph/build", reqOpts{Body: map[string]any{"root": "", "repo_ref": ""}})
	if badBuild.Status != 422 || errorCode(badBuild) != "VALIDATION_ERROR" {
		t.Fatalf("bad build=%d %v", badBuild.Status, badBuild.Body)
	}
	badKind := api.request("POST", "/v1/code-graph/edges", reqOpts{Body: map[string]any{"edges": []any{
		map[string]any{"from_ref": "a", "to_ref": "b", "kind": "calls"},
	}}})
	if badKind.Status != 422 || errorCode(badKind) != "VALIDATION_ERROR" {
		t.Fatalf("bad edge kind=%d %v", badKind.Status, badKind.Body)
	}
	selfEdge := api.request("POST", "/v1/code-graph/edges", reqOpts{Body: map[string]any{"edges": []any{
		map[string]any{"from_ref": "a", "to_ref": "a", "kind": "related"},
	}}})
	if selfEdge.Status != 422 || errorCode(selfEdge) != "VALIDATION_ERROR" {
		t.Fatalf("self edge=%d %v", selfEdge.Status, selfEdge.Body)
	}
	badProfile := api.request("POST", "/v1/tasks/"+getStr(manualTask["id"])+"/profile", reqOpts{Body: map[string]any{"apply": false, "max_needs": 0}})
	if badProfile.Status != 422 || errorCode(badProfile) != "VALIDATION_ERROR" {
		t.Fatalf("bad profile=%d %v", badProfile.Status, badProfile.Body)
	}
	missingKind := api.request("GET", "/v1/code-graph/edges?kind=calls", reqOpts{})
	if missingKind.Status != 422 || errorCode(missingKind) != "VALIDATION_ERROR" {
		t.Fatalf("bad kind query=%d %v", missingKind.Status, missingKind.Body)
	}
	sessionBuild := api.request("POST", "/v1/code-graph/build", reqOpts{Token: token, Body: map[string]any{"root": root, "repo_ref": r}})
	if sessionBuild.Status != 403 {
		t.Fatalf("session build=%d %v", sessionBuild.Status, sessionBuild.Body)
	}
}

func fooIDToRef() string { return "repo://proj/pkg/foo.go" }
