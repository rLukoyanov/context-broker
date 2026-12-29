package codegraph

import (
	"testing"

	"github.com/context-broker/context-broker/internal/codegraph/tsindex"
)

func semanticFiles() map[string]*fileEntry {
	mk := func(name, ref string) *fileEntry {
		return &fileEntry{rel: name, ref: ref, ext: ".go"}
	}
	return map[string]*fileEntry{
		"a.go":   mk("a.go", "repo://r/a.go"),
		"b.go":   mk("b.go", "repo://r/b.go"),
		"c.go":   mk("c.go", "repo://r/c.go"),
		"d.go":   mk("d.go", "repo://r/d.go"),
		"e.go":   mk("e.go", "repo://r/e.go"),
		"f.go":   mk("f.go", "repo://r/f.go"),
		"g.go":   mk("g.go", "repo://r/g.go"),
		"h.go":   mk("h.go", "repo://r/h.go"),
		"py.py":  mk("py.py", "repo://r/py.py"),
		"web.ts": mk("web.ts", "repo://r/web.ts"),
	}
}

func TestSemanticReferenceEdgesResolutionRules(t *testing.T) {
	files := semanticFiles()
	res := tsindex.Result{
		Available: true,
		Files: map[string]tsindex.FileResult{
			"a.go": {
				Language: "go",
				References: map[string]int{
					"Foo": 2, "Bar": 1, "Dup": 1, "TooMany": 1, "PyOnly": 1, "Missing": 1,
				},
			},
			"b.go": {
				Language: "go",
				Definitions: []tsindex.Definition{
					{Name: "Foo", Exported: true}, {Name: "Bar", Exported: true},
				},
			},
			"c.go": {
				Language:    "go",
				Definitions: []tsindex.Definition{{Name: "Bar", Exported: true}},
				References:  map[string]int{"Foo": 5}, // defines Foo? no; tests refs from c→b
			},
			"d.go": {
				Language:    "go",
				Definitions: []tsindex.Definition{{Name: "Dup", Exported: true}, {Name: "TooMany", Exported: true}},
			},
			"e.go": {
				Language:    "go",
				Definitions: []tsindex.Definition{{Name: "Dup", Exported: true}, {Name: "TooMany", Exported: true}},
			},
			"f.go": {
				Language:    "go",
				Definitions: []tsindex.Definition{{Name: "TooMany", Exported: true}},
			},
			"g.go": {
				Language:    "go",
				Definitions: []tsindex.Definition{{Name: "localOnly", Exported: false}},
				References:  map[string]int{"localOnly": 1},
			},
			"h.go": {
				Language:    "python",
				Definitions: []tsindex.Definition{{Name: "PyOnly", Exported: true}},
			},
			"py.py": {Language: "python"},
		},
	}
	acc := newEdgeAccumulator()
	added := addSemanticReferenceEdges(acc, files, res)
	if added != 5 {
		t.Fatalf("added=%d, want 5 edges: %+v", added, acc.sorted())
	}
	find := func(from, to string) *Edge {
		for i := range acc.sorted() {
			e := &acc.sorted()[i]
			if e.FromRef == from && e.ToRef == to && e.Kind == "reference" {
				return e
			}
		}
		return nil
	}
	aToB := find("repo://r/a.go", "repo://r/b.go")
	if aToB == nil {
		t.Fatalf("missing a.go -> b.go: %+v", acc.sorted())
	}
	if aToB.Confidence != 0.7 || aToB.Weight != 3 {
		t.Fatalf("a->b edge=%+v, want conf 0.7 weight 3", aToB)
	}
	if aToB.Evidence["tool"] != "tree-sitter" || aToB.Evidence["language"] != "go" {
		t.Fatalf("a->b evidence=%+v", aToB.Evidence)
	}
	syms, _ := aToB.Evidence["symbols"].([]string)
	if len(syms) != 2 || syms[0] != "Foo" || syms[1] != "Bar" {
		t.Fatalf("a->b symbols=%v, want [Foo Bar]", syms)
	}
	// Bar is also defined in c.go; a.go references Bar => ambiguous 2 defs.
	aToC := find("repo://r/a.go", "repo://r/c.go")
	if aToC == nil || aToC.Confidence != 0.45 {
		t.Fatalf("a->c edge=%+v, want conf 0.45", aToC)
	}
	// c.go references Foo defined only in b.go; note a.go's Bar does not affect.
	cToB := find("repo://r/c.go", "repo://r/b.go")
	if cToB == nil || cToB.Weight != 5 || cToB.Confidence != 0.7 {
		t.Fatalf("c->b edge=%+v", cToB)
	}
	// Dup and TooMany both have 2/3 definitions. Dup (2) yields edges with 0.45;
	// TooMany (3) is skipped.
	if find("repo://r/a.go", "repo://r/d.go") == nil ||
		find("repo://r/a.go", "repo://r/e.go") == nil {
		t.Fatalf("missing ambiguous Dup edges: %+v", acc.sorted())
	}
	if find("repo://r/a.go", "repo://r/f.go") != nil {
		t.Fatalf("TooMany should be skipped: %+v", acc.sorted())
	}
	// Same-file reference is ignored.
	if find("repo://r/g.go", "repo://r/g.go") != nil {
		t.Fatalf("self edge should not exist")
	}
	// Cross-language references do not connect (a.go -> py.py).
	if find("repo://r/a.go", "repo://r/py.py") != nil {
		t.Fatalf("cross-language edge should not exist")
	}
	// Unavailable engine adds nothing.
	acc2 := newEdgeAccumulator()
	if addSemanticReferenceEdges(acc2, files, tsindex.Result{Files: res.Files}) != 0 || len(acc2.sorted()) != 0 {
		t.Fatalf("unavailable engine should not add edges")
	}
}

func TestSemanticReferenceEdgesUnexportedAndSinglePair(t *testing.T) {
	files := semanticFiles()
	res := tsindex.Result{
		Available: true,
		Files: map[string]tsindex.FileResult{
			"a.go": {Language: "go", References: map[string]int{"secret": 2}},
			"b.go": {Language: "go", Definitions: []tsindex.Definition{{Name: "secret", Exported: false}}},
		},
	}
	acc := newEdgeAccumulator()
	if addSemanticReferenceEdges(acc, files, res) != 1 {
		t.Fatalf("expected one edge, got %+v", acc.sorted())
	}
	e := acc.sorted()[0]
	if e.Confidence != 0.595 {
		t.Fatalf("non-exported confidence=%v, want 0.595", e.Confidence)
	}
	if e.Weight != 2 {
		t.Fatalf("weight=%v, want 2", e.Weight)
	}
}
