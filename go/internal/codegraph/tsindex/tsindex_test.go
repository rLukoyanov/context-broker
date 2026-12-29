package tsindex

import (
	"testing"
)

func runAnalyze(t *testing.T, rel, ext, content string) Result {
	t.Helper()
	return Analyze([]File{{Rel: rel, Ext: ext, Content: content}})
}

func defMap(res Result, rel string) map[string]bool {
	out := map[string]bool{}
	fr := res.Files[rel]
	for _, d := range fr.Definitions {
		out[d.Name] = d.Exported
	}
	return out
}

func TestAnalyzeUnavailableWithoutCGO(t *testing.T) {
	// With CGO enabled Analyze.Available is true; with CGO disabled the stub
	// returns false and all tests below are skipped.
	res := Analyze([]File{{Rel: "a.go", Ext: ".go", Content: "package p\nfunc Hello() {}\n"}})
	if res.Available {
		if got := defMap(res, "a.go"); !got["Hello"] {
			t.Fatalf("go defs=%v", got)
		}
	} else if len(res.Files) != 0 {
		t.Fatalf("stub result should be empty: %+v", res)
	}
}

func TestAnalyzeGo(t *testing.T) {
	res := runAnalyze(t, "pkg/service.go", ".go", `package pkg

import "example.com/x/y"

type Service struct{}
type Runner interface { RunTask() error }

func (s *Service) Start() error { return y.DoThing(helper()) }
func helper() string { return "x" }
var DefaultService = NewService()
const MaxRetries = 3
`)
	if !res.Available {
		t.Skip("tree-sitter requires cgo")
	}
	defs := defMap(res, "pkg/service.go")
	for name, wantExported := range map[string]bool{
		"Service": true, "Runner": true, "Start": true,
		"helper": false, "DefaultService": true, "MaxRetries": true,
	} {
		got, ok := defs[name]
		if !ok || got != wantExported {
			t.Errorf("go def %q = (%v,%v), want exported=%v", name, got, ok, wantExported)
		}
	}
	refs := res.Files["pkg/service.go"].References
	for name, want := range map[string]int{"DoThing": 1, "helper": 1, "NewService": 1} {
		if refs[name] != want {
			t.Errorf("go ref %q = %d, want %d (all refs=%v)", name, refs[name], want, refs)
		}
	}
}

func TestAnalyzePython(t *testing.T) {
	res := runAnalyze(t, "py/service.py", ".py", `class Service:
    def run_task(self):
        return helper() + thing(1)

def helper():
    return 1

def _private():
    return 2

def __dunder__():
    return 3

obj.method()
`)
	if !res.Available {
		t.Skip("tree-sitter requires cgo")
	}
	defs := defMap(res, "py/service.py")
	for name, wantExported := range map[string]bool{
		"Service": true, "run_task": true, "helper": true, "_private": false,
	} {
		got, ok := defs[name]
		if !ok || got != wantExported {
			t.Errorf("python def %q = (%v,%v), want exported=%v", name, got, ok, wantExported)
		}
	}
	if _, ok := defs["__dunder__"]; ok {
		t.Errorf("dunder def should be skipped: %v", defs)
	}
	refs := res.Files["py/service.py"].References
	for name, want := range map[string]int{"helper": 1, "thing": 1, "method": 1} {
		if refs[name] != want {
			t.Errorf("python ref %q = %d, want %d (all refs=%v)", name, refs[name], want, refs)
		}
	}
}

func TestAnalyzeTypeScriptAndTSX(t *testing.T) {
	ts := runAnalyze(t, "web/service.ts", ".ts", `import { util } from "./util";
export interface User { name: string }
export class Service implements User {
  run(a: number): string { return util(a) + this.helper(); }
  private helper() { return "x"; }
}
export const makeService = (): Service => new Service();
function localOnly() {}
`)
	if !ts.Available {
		t.Skip("tree-sitter requires cgo")
	}
	defs := defMap(ts, "web/service.ts")
	for name, wantExported := range map[string]bool{
		"User": true, "Service": true, "run": true, "helper": true,
		"makeService": true, "localOnly": false,
	} {
		got, ok := defs[name]
		if !ok || got != wantExported {
			t.Errorf("ts def %q = (%v,%v), want exported=%v", name, got, ok, wantExported)
		}
	}
	refs := ts.Files["web/service.ts"].References
	for name, want := range map[string]int{"util": 1, "helper": 1, "Service": 1} {
		if refs[name] != want {
			t.Errorf("ts ref %q = %d, want %d (all refs=%v)", name, refs[name], want, refs)
		}
	}

	tsx := runAnalyze(t, "web/view.tsx", ".tsx", `import { Card } from "./card";
export function App() { return <Card />; }
`)
	defs = defMap(tsx, "web/view.tsx")
	if !defs["App"] {
		t.Errorf("tsx App def missing/not exported: %v", defs)
	}
	if refs := tsx.Files["web/view.tsx"].References; refs["Card"] != 1 {
		t.Errorf("tsx Card ref=%d, want 1 (all=%v)", refs["Card"], refs)
	}
}

func TestAnalyzeJavaScript(t *testing.T) {
	res := runAnalyze(t, "web/legacy.js", ".js", `import { util } from "./util.js";
export function run() { return util(); }
class Foo { bar() { return baz(); } }
const arrow = () => qux();
const logger = { log() {}, warn() {} };
`)
	if !res.Available {
		t.Skip("tree-sitter requires cgo")
	}
	defs := defMap(res, "web/legacy.js")
	for name, wantExported := range map[string]bool{
		"run": true, "Foo": false, "bar": false, "arrow": false,
	} {
		got, ok := defs[name]
		if !ok || got != wantExported {
			t.Errorf("js def %q = (%v,%v), want exported=%v", name, got, ok, wantExported)
		}
	}
	if _, ok := defs["log"]; ok {
		t.Errorf("object literal method must not be a definition: %v", defs)
	}
	if _, ok := defs["warn"]; ok {
		t.Errorf("object literal method must not be a definition: %v", defs)
	}
	refs := res.Files["web/legacy.js"].References
	for name, want := range map[string]int{"util": 1, "baz": 1, "qux": 1} {
		if refs[name] != want {
			t.Errorf("js ref %q = %d, want %d (all refs=%v)", name, refs[name], want, refs)
		}
	}
}

func TestAnalyzeJava(t *testing.T) {
	res := runAnalyze(t, "src/Service.java", ".java", `package com.shop;

public class Service {
  private Helper helper;
  public String run(int x) { return Helper.format(x) + helper.goNow(); }
  class Inner { void goNow() {} }
}
`)
	if !res.Available {
		t.Skip("tree-sitter requires cgo")
	}
	defs := defMap(res, "src/Service.java")
	for name, wantExported := range map[string]bool{
		"Service": true, "run": true, "Inner": false, "goNow": false,
	} {
		got, ok := defs[name]
		if !ok || got != wantExported {
			t.Errorf("java def %q = (%v,%v), want exported=%v", name, got, ok, wantExported)
		}
	}
	refs := res.Files["src/Service.java"].References
	for name, want := range map[string]int{"Helper": 1, "format": 1, "goNow": 1} {
		if refs[name] != want {
			t.Errorf("java ref %q = %d, want %d (all refs=%v)", name, refs[name], want, refs)
		}
	}
}

func TestAnalyzeToleratesSyntaxErrors(t *testing.T) {
	res := runAnalyze(t, "broken.go", ".go", "package p\nfunc Broken( {\nfunc StillFound() {}\n")
	if !res.Available {
		t.Skip("tree-sitter requires cgo")
	}
	// Tree-sitter recovers from syntax errors and still parses the rest.
	if len(res.Files) == 0 {
		t.Fatalf("expected partial parse result, got %+v", res)
	}
}
