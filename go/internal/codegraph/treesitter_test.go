package codegraph

import (
	"strings"
	"testing"

	"github.com/context-broker/context-broker/internal/codegraph/tsindex"
)

func TestBuildTreeSitterReferenceEdges(t *testing.T) {
	if !tsindex.Available() {
		t.Skip("tree-sitter requires cgo")
	}
	root := t.TempDir()
	writeRepoFile(t, root, "go.mod", "module example.com/shop\n\ngo 1.22\n")
	writeRepoFile(t, root, "g/helper.go", "package g\n\nfunc SharedGoHelper() int { return 1 }\n")
	writeRepoFile(t, root, "g/use.go", "package g\n\nfunc UseGo() int { return SharedGoHelper() }\n")
	writeRepoFile(t, root, "g/broken.go", "package g\n\nfunc Broken( {\n")
	writeRepoFile(t, root, "py/helper.py", "def compute_total():\n    return 1\n")
	writeRepoFile(t, root, "py/app.py", "from helper import compute_total\n\ndef run():\n    return compute_total()\n")
	writeRepoFile(t, root, "web/util.ts", "export function formatName(n: string): string { return n; }\n")
	writeRepoFile(t, root, "web/app.ts", "import { formatName } from \"./util\";\nexport function runApp(): string { return formatName(\"a\"); }\n")
	writeRepoFile(t, root, "web/card.tsx", "export function Card() { return null; }\n")
	writeRepoFile(t, root, "web/view.tsx", "import { Card } from \"./card\";\nexport function View() { return <Card />; }\n")
	writeRepoFile(t, root, "web/legacy_util.js", "export function legacyUtil() { return 1; }\n")
	writeRepoFile(t, root, "web/legacy_run.js", "import { legacyUtil } from \"./legacy_util.js\";\nexport function legacyRun() { return legacyUtil(); }\n")
	writeRepoFile(t, root, "src/Helper.java", "public class Helper {\n  public static int formatValue() { return 1; }\n}\n")
	writeRepoFile(t, root, "src/App.java", "public class App {\n  public int runApp() { return Helper.formatValue(); }\n}\n")

	graph, err := Build(Options{Root: root, RepoRef: "repo://proj"})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !graph.Stats.TreeSitter {
		t.Fatal("tree_sitter stats should be true with cgo")
	}
	if graph.Stats.Symbols < 10 || graph.Stats.ReferenceEdges < 6 {
		t.Fatalf("stats=%+v", graph.Stats)
	}
	const r = "repo://proj/"
	type wantEdge struct {
		from, to, symbol string
	}
	wants := []wantEdge{
		{r + "g/use.go", r + "g/helper.go", "SharedGoHelper"},
		{r + "py/app.py", r + "py/helper.py", "compute_total"},
		{r + "web/app.ts", r + "web/util.ts", "formatName"},
		{r + "web/view.tsx", r + "web/card.tsx", "Card"},
		{r + "web/legacy_run.js", r + "web/legacy_util.js", "legacyUtil"},
		{r + "src/App.java", r + "src/Helper.java", "formatValue"},
	}
	for _, w := range wants {
		var found *Edge
		for i := range graph.Edges {
			e := &graph.Edges[i]
			if e.Kind == "reference" && e.FromRef == w.from && e.ToRef == w.to {
				found = e
				break
			}
		}
		if found == nil {
			t.Errorf("missing reference edge %s -> %s; refs=%v", w.from, w.to, referenceEdgeSummary(graph.Edges))
			continue
		}
		if found.Evidence["tool"] != "tree-sitter" {
			t.Errorf("edge %s -> %s tool=%v", w.from, w.to, found.Evidence["tool"])
		}
		if found.Confidence != 0.7 {
			t.Errorf("edge %s -> %s confidence=%v, want 0.7", w.from, w.to, found.Confidence)
		}
		symbols, _ := found.Evidence["symbols"].([]string)
		if !containsString(symbols, w.symbol) {
			t.Errorf("edge %s -> %s symbols=%v, want %q", w.from, w.to, symbols, w.symbol)
		}
	}

	// Profile integration: write-scope seed on use.go pulls helper.go through
	// the tree-sitter reference edge even without an import between files.
	refs := []string{
		"g/use.go", "g/helper.go", "py/app.py", "py/helper.py",
		"web/app.ts", "web/util.ts", "web/view.tsx", "web/card.tsx",
		"web/legacy_run.js", "web/legacy_util.js", "src/App.java", "src/Helper.java",
	}
	artifacts := make([]ArtifactInfo, 0, len(refs))
	for _, rel := range refs {
		artifacts = append(artifacts, artifactFor(r+rel))
	}
	prof := Profile(artifacts, graph.Edges, ProfileOptions{
		WriteScope: []string{r + "g/use.go"},
		MaxNeeds:   10,
	})
	var helperNeed string
	var helperConf float64
	for _, n := range prof.Needs {
		if n.Ref == r+"g/helper.go" {
			helperNeed = n.Necessity
			helperConf = n.Confidence
		}
	}
	if helperNeed != "should" || helperConf != 0.56 {
		t.Fatalf("helper need=%q conf=%v, needs=%+v", helperNeed, helperConf, prof.Needs)
	}
	// Java cross-file reference should work without import heuristics.
	javaProf := Profile(artifacts, graph.Edges, ProfileOptions{
		WriteScope: []string{r + "src/App.java"},
		MaxNeeds:   10,
	})
	foundJava := false
	for _, n := range javaProf.Needs {
		if n.Ref == r+"src/Helper.java" {
			foundJava = true
		}
	}
	if !foundJava {
		t.Fatalf("java helper missing from profile: %+v", javaProf.Needs)
	}
}

func referenceEdgeSummary(edges []Edge) []string {
	out := []string{}
	for _, e := range edges {
		if e.Kind == "reference" {
			syms, _ := e.Evidence["symbols"].([]string)
			out = append(out, e.FromRef+"->"+e.ToRef+" "+strings.Join(syms, ","))
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
