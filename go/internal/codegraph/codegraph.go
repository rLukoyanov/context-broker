// Package codegraph builds and queries a lightweight code graph used to
// auto-profile task context needs.
//
// The indexer scans a checkout and derives file-level edges from imports (Go,
// Python, JS/TS), test naming conventions, git co-change history and
// tree-sitter symbol references (Go, Python, JS/TS/TSX, Java). Richer graphs
// from LSP/SCIP can still be pushed as external edges
// (kinds symbol/reference/related/imports/test_of) through the control API.
//
// The package accesses only the filesystem and git command, with no database:
// service stores edges in PostgreSQL and resolves artifact identities when
// profiling a task.
package codegraph

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/context-broker/context-broker/internal/codegraph/tsindex"
)

// Edge is one directed relationship between two artifact refs.
type Edge struct {
	FromRef    string         `json:"from_ref"`
	ToRef      string         `json:"to_ref"`
	Kind       string         `json:"kind"`
	Weight     float64        `json:"weight"`
	Confidence float64        `json:"confidence"`
	Evidence   map[string]any `json:"evidence,omitempty"`
}

// BuildStats summarizes what an indexer run found.
type BuildStats struct {
	Files          int  `json:"files"`
	Imports        int  `json:"imports"`
	TestLinks      int  `json:"test_links"`
	CoChangeEdges  int  `json:"co_change_edges"`
	Symbols        int  `json:"symbols"`
	ReferenceEdges int  `json:"reference_edges"`
	TreeSitter     bool `json:"tree_sitter"`
	GitUsed        bool `json:"git_used"`
	SkippedFiles   int  `json:"skipped_files"`
}

// Graph is the result of scanning a checkout.
type Graph struct {
	RepoRef string     `json:"repo_ref"`
	Refs    []string   `json:"refs"`
	Edges   []Edge     `json:"edges"`
	Stats   BuildStats `json:"stats"`
}

// Options controls Build.
type Options struct {
	Root       string
	RepoRef    string
	IncludeGit bool
	MaxCommits int   // git log depth, default 200, cap 1000
	MaxBytes   int64 // per-file size limit, default 1 MiB
}

// Supported manual/derived edge kinds.
var EdgeKinds = []string{"imports", "test_of", "co_change", "symbol", "reference", "related"}

var (
	skipDirs = map[string]bool{
		"node_modules": true, "vendor": true, "dist": true, "build": true, "target": true,
		"venv": true, "__pycache__": true, "coverage": true, "testdata": true,
	}
	supportedExt = map[string]bool{
		".go": true, ".py": true, ".js": true, ".jsx": true, ".ts": true, ".tsx": true,
		".mjs": true, ".cjs": true, ".java": true,
	}
	jsExts = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}
)

type fileEntry struct {
	rel     string
	ref     string
	ext     string
	content string
}

type goModule struct {
	dir  string // slash-separated relative dir, "" for repo root
	path string
}

type edgeKey struct {
	from, to, kind string
}

type edgeAccumulator struct {
	edges map[edgeKey]Edge
}

func newEdgeAccumulator() *edgeAccumulator {
	return &edgeAccumulator{edges: map[edgeKey]Edge{}}
}

func (a *edgeAccumulator) add(e Edge) {
	if e.FromRef == "" || e.ToRef == "" || e.FromRef == e.ToRef || e.Kind == "" {
		return
	}
	if e.Weight <= 0 {
		e.Weight = 1
	}
	e.Confidence = math.Max(0, math.Min(1, e.Confidence))
	key := edgeKey{e.FromRef, e.ToRef, e.Kind}
	if old, ok := a.edges[key]; ok {
		if e.Weight > old.Weight {
			old.Weight = e.Weight
		}
		if e.Confidence > old.Confidence {
			old.Confidence = e.Confidence
		}
		if len(old.Evidence) == 0 {
			old.Evidence = e.Evidence
		}
		a.edges[key] = old
		return
	}
	a.edges[key] = e
}

func (a *edgeAccumulator) sorted() []Edge {
	out := make([]Edge, 0, len(a.edges))
	for _, e := range a.edges {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FromRef != out[j].FromRef {
			return out[i].FromRef < out[j].FromRef
		}
		if out[i].ToRef != out[j].ToRef {
			return out[i].ToRef < out[j].ToRef
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

// Build scans root and returns file-level edges addressed by repo_ref + rel.
func Build(opts Options) (*Graph, error) {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		return nil, errors.New("root is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("root %q is not a directory", absRoot)
	}
	repoRef := strings.TrimSpace(opts.RepoRef)
	if repoRef == "" {
		return nil, errors.New("repo_ref is required")
	}
	if !strings.HasSuffix(repoRef, "/") {
		repoRef += "/"
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}

	files := map[string]*fileEntry{}
	var modules []goModule
	stats := BuildStats{}
	err = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != absRoot && (skipDirs[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		relOS, err := filepath.Rel(absRoot, p)
		if err != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if name == "go.mod" {
			data, err := os.ReadFile(p)
			if err == nil {
				if mod := parseGoModule(data); mod != "" {
					dir := dirOf(rel)
					modules = append(modules, goModule{dir: dir, path: mod})
				}
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !supportedExt[ext] {
			return nil
		}
		di, err := d.Info()
		if err != nil || di.Size() > maxBytes {
			stats.SkippedFiles++
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			stats.SkippedFiles++
			return nil
		}
		files[rel] = &fileEntry{rel: rel, ref: repoRef + rel, ext: ext, content: string(data)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	stats.Files = len(files)

	// Stable iteration order.
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	acc := newEdgeAccumulator()

	// Tree-sitter semantic pass: extract definitions/references per file and
	// link cross-file references within the same language family. When built
	// without CGO, tsindex.Analyze returns Available=false and this is a no-op.
	tsInput := make([]tsindex.File, 0, len(rels))
	for _, rel := range rels {
		f := files[rel]
		tsInput = append(tsInput, tsindex.File{Rel: rel, Ext: f.ext, Content: f.content})
	}
	tsResult := tsindex.Analyze(tsInput)
	stats.TreeSitter = tsResult.Available
	stats.Symbols = tsResult.Symbols
	addSemanticReferenceEdges(acc, files, tsResult)

	// Sort modules by descending directory depth so nested go.mod wins.
	sort.SliceStable(modules, func(i, j int) bool { return len(modules[i].dir) > len(modules[j].dir) })

	importCount := 0
	for _, rel := range rels {
		f := files[rel]
		switch f.ext {
		case ".go":
			mod := moduleForFile(modules, rel)
			for _, imp := range goImports(f.content) {
				targets := resolveGoImport(files, modules, mod, imp)
				for _, target := range targets {
					acc.add(Edge{FromRef: f.ref, ToRef: target.ref, Kind: "imports", Weight: 1, Confidence: 0.7,
						Evidence: map[string]any{"language": "go", "import": imp}})
					importCount++
				}
			}
		case ".py":
			for _, imp := range pythonImports(f.content) {
				target := resolvePythonImport(files, rel, imp)
				if target != nil {
					acc.add(Edge{FromRef: f.ref, ToRef: target.ref, Kind: "imports", Weight: 1, Confidence: 0.7,
						Evidence: map[string]any{"language": "python", "import": imp.raw}})
					importCount++
				}
			}
		case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs":
			for _, spec := range jsImports(f.content) {
				target := resolveJSImport(files, rel, spec)
				if target != nil {
					acc.add(Edge{FromRef: f.ref, ToRef: target.ref, Kind: "imports", Weight: 1, Confidence: 0.75,
						Evidence: map[string]any{"language": "js", "import": spec}})
					importCount++
				}
			}
		}
	}

	testLinks := 0
	for _, rel := range rels {
		f := files[rel]
		if source := testSourceRel(files, rel); source != "" {
			acc.add(Edge{FromRef: f.ref, ToRef: files[source].ref, Kind: "test_of", Weight: 1, Confidence: 1,
				Evidence: map[string]any{"language": strings.TrimPrefix(f.ext, "."), "rule": "naming"}})
			testLinks++
		}
	}

	coCount := 0
	if opts.IncludeGit {
		coEdges, used, err := coChangeEdges(absRoot, files, opts.MaxCommits)
		if err != nil {
			// Git history is an optional enrichment: a non-git checkout or a
			// missing git binary must not fail the whole index.
			used = false
		}
		if used {
			stats.GitUsed = true
		}
		for _, e := range coEdges {
			acc.add(e)
			coCount++
		}
	}

	edges := acc.sorted()
	// Recount after dedupe so stats reflect stored edges.
	stats.Imports, stats.TestLinks, stats.CoChangeEdges, stats.ReferenceEdges = 0, 0, 0, 0
	for _, e := range edges {
		switch e.Kind {
		case "imports":
			stats.Imports++
		case "test_of":
			stats.TestLinks++
		case "co_change":
			stats.CoChangeEdges++
		case "reference":
			stats.ReferenceEdges++
		}
	}
	_ = importCount
	_ = testLinks
	_ = coCount
	refs := make([]string, 0, len(rels))
	for _, rel := range rels {
		refs = append(refs, files[rel].ref)
	}
	return &Graph{RepoRef: repoRef, Refs: refs, Edges: edges, Stats: stats}, nil
}

func parseGoModule(data []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "module ") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "module "))
			rest = strings.Trim(rest, `"`)
			if i := strings.Index(rest, "//"); i >= 0 {
				rest = strings.TrimSpace(rest[:i])
			}
			return rest
		}
	}
	return ""
}

// dirOf returns the slash-separated directory of rel ("" for repo root).
func dirOf(rel string) string {
	d := path.Dir(rel)
	if d == "." {
		return ""
	}
	return d
}

func moduleForFile(modules []goModule, rel string) *goModule {
	dir := dirOf(rel)
	for i := range modules {
		m := &modules[i]
		if m.dir == "" || dir == m.dir || strings.HasPrefix(dir, m.dir+"/") {
			return m
		}
	}
	return nil
}

var (
	goImportBlockRe  = regexp.MustCompile(`(?ms)^\s*import\s*\((.*?)\)`)
	goImportSingleRe = regexp.MustCompile(`(?m)^\s*import\s+(?:[\w.]+\s+)?"([^"]+)"`)
	quotedRe         = regexp.MustCompile(`"([^"]+)"`)
)

func goImports(content string) []string {
	set := map[string]bool{}
	for _, m := range goImportBlockRe.FindAllStringSubmatch(content, -1) {
		for _, q := range quotedRe.FindAllStringSubmatch(m[1], -1) {
			set[q[1]] = true
		}
	}
	for _, m := range goImportSingleRe.FindAllStringSubmatch(content, -1) {
		set[m[1]] = true
	}
	out := make([]string, 0, len(set))
	for imp := range set {
		out = append(out, imp)
	}
	sort.Strings(out)
	return out
}

func resolveGoImport(files map[string]*fileEntry, _ []goModule, mod *goModule, imp string) []*fileEntry {
	if mod == nil {
		return nil
	}
	if imp != mod.path && !strings.HasPrefix(imp, mod.path+"/") {
		return nil
	}
	sub := strings.TrimPrefix(strings.TrimPrefix(imp, mod.path), "/")
	targetDir := mod.dir
	if sub != "" {
		targetDir = path.Join(targetDir, sub)
	}
	targetDir = strings.TrimPrefix(path.Clean(targetDir), "./")
	if targetDir == "." {
		targetDir = ""
	}
	var sources, tests []*fileEntry
	for rel, f := range files {
		if f.ext != ".go" || dirOf(rel) != targetDir {
			continue
		}
		if strings.HasSuffix(rel, "_test.go") {
			tests = append(tests, f)
		} else {
			sources = append(sources, f)
		}
	}
	out := sources
	if len(out) == 0 {
		out = tests
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out
}

type pythonImport struct {
	raw    string
	module string
	dots   int
}

var (
	pyFromRe   = regexp.MustCompile(`(?m)^\s*from\s+(\.*)([A-Za-z_][\w.]*)?\s+import\b`)
	pyImportRe = regexp.MustCompile(`(?m)^\s*import\s+([A-Za-z_][\w.]*(?:\s*,\s*[A-Za-z_][\w.]*)*)`)
)

func pythonImports(content string) []pythonImport {
	seen := map[string]bool{}
	var out []pythonImport
	add := func(pi pythonImport) {
		if pi.module == "" && pi.dots == 0 {
			return
		}
		key := fmt.Sprintf("%d:%s", pi.dots, pi.module)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, pi)
	}
	for _, m := range pyFromRe.FindAllStringSubmatch(content, -1) {
		dots := len(m[1])
		mod := strings.Trim(m[2], ".")
		add(pythonImport{raw: strings.TrimSpace(m[0]), module: mod, dots: dots})
	}
	for _, m := range pyImportRe.FindAllStringSubmatch(content, -1) {
		for _, part := range strings.Split(m[1], ",") {
			mod := strings.TrimSpace(part)
			if mod == "" {
				continue
			}
			add(pythonImport{raw: "import " + mod, module: mod})
		}
	}
	return out
}

func resolvePythonImport(files map[string]*fileEntry, rel string, imp pythonImport) *fileEntry {
	dir := dirOf(rel)
	if imp.dots > 0 {
		for i := 1; i < imp.dots; i++ {
			if dir == "" {
				return nil
			}
			dir = dirOf(dir)
		}
	} else {
		dir = ""
	}
	base := strings.ReplaceAll(imp.module, ".", "/")
	if base != "" {
		if dir != "" {
			base = path.Join(dir, base)
		}
		base = strings.TrimPrefix(path.Clean(base), "./")
	} else {
		base = dir
	}
	if base == "." {
		base = ""
	}
	candidates := []string{}
	if base != "" {
		candidates = append(candidates, base+".py", base+"/__init__.py")
	} else {
		candidates = append(candidates, "__init__.py")
	}
	for _, c := range candidates {
		if f, ok := files[c]; ok {
			return f
		}
	}
	return nil
}

var (
	jsImportFromRe = regexp.MustCompile(`(?m)(?:import|export)\s+(?:type\s+)?[^;'"` + "`" + `]*?from\s*['"]([^'"]+)['"]`)
	jsImportCallRe = regexp.MustCompile(`(?m)(?:require|import)\s*\(\s*['"]([^'"]+)['"]\s*\)`)
)

func jsImports(content string) []string {
	set := map[string]bool{}
	for _, re := range []*regexp.Regexp{jsImportFromRe, jsImportCallRe} {
		for _, m := range re.FindAllStringSubmatch(content, -1) {
			spec := strings.TrimSpace(m[1])
			if strings.HasPrefix(spec, ".") {
				set[spec] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for spec := range set {
		out = append(out, spec)
	}
	sort.Strings(out)
	return out
}

func resolveJSImport(files map[string]*fileEntry, rel, spec string) *fileEntry {
	base := path.Clean(path.Join(dirOf(rel), spec))
	if base == ".." || strings.HasPrefix(base, "../") {
		return nil
	}
	candidates := []string{base}
	if path.Ext(base) == "" {
		for _, ext := range jsExts {
			candidates = append(candidates, base+ext)
		}
		for _, ext := range jsExts {
			candidates = append(candidates, path.Join(base, "index"+ext))
		}
	} else if strings.HasSuffix(base, ".js") {
		// TypeScript ESM often imports "./foo.js" while the source is foo.ts.
		stem := strings.TrimSuffix(base, ".js")
		candidates = append(candidates, stem+".ts", stem+".tsx")
	}
	for _, c := range candidates {
		if f, ok := files[c]; ok {
			return f
		}
	}
	return nil
}

var jsTestRe = regexp.MustCompile(`^(.*)\.(test|spec)\.(tsx?|jsx?|mjs|cjs)$`)

func testSourceRel(files map[string]*fileEntry, rel string) string {
	dir := dirOf(rel)
	base := path.Base(rel)
	join := func(name string) string {
		if dir == "" {
			return name
		}
		return dir + "/" + name
	}
	exists := func(name string) bool {
		_, ok := files[join(name)]
		return ok
	}
	switch {
	case strings.HasSuffix(base, "_test.go"):
		cand := strings.TrimSuffix(base, "_test.go") + ".go"
		if exists(cand) {
			return join(cand)
		}
	case strings.HasSuffix(base, ".py") && strings.HasPrefix(base, "test_"):
		cand := strings.TrimPrefix(base, "test_")
		if exists(cand) {
			return join(cand)
		}
	case strings.HasSuffix(base, "_test.py"):
		cand := strings.TrimSuffix(base, "_test.py") + ".py"
		if exists(cand) {
			return join(cand)
		}
	case strings.HasSuffix(base, "Test.java"):
		cand := strings.TrimSuffix(base, "Test.java") + ".java"
		if exists(cand) {
			return join(cand)
		}
	default:
		if m := jsTestRe.FindStringSubmatch(base); m != nil {
			stem, ext := m[1], m[3]
			cands := []string{stem + "." + ext, stem + ".ts", stem + ".tsx", stem + ".js", stem + ".jsx"}
			for _, cand := range cands {
				if exists(cand) {
					return join(cand)
				}
			}
		}
	}
	return ""
}

// coChangeEdges mines git history for file pairs that changed in the same
// commit. Confidence is co-occurrence count divided by the larger change count
// of the two files, so 1.0 means every change to either file was together.
func coChangeEdges(root string, files map[string]*fileEntry, maxCommits int) ([]Edge, bool, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, false, err
	}
	if maxCommits <= 0 {
		maxCommits = 200
	}
	if maxCommits > 1000 {
		maxCommits = 1000
	}
	cmd := exec.Command("git", "-C", root, "log", "--relative", "--name-only", "--no-renames",
		"--pretty=format:__CB_COMMIT__", "-n", fmt.Sprintf("%d", maxCommits))
	out, err := cmd.Output()
	if err != nil {
		return nil, false, err
	}
	const marker = "__CB_COMMIT__"
	var commits [][]string
	var cur []string
	seenInCommit := map[string]bool{}
	flush := func() {
		if len(cur) > 0 {
			commits = append(commits, cur)
		}
		cur = nil
		seenInCommit = map[string]bool{}
	}
	for _, rawLine := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if line == marker {
			flush()
			continue
		}
		rel := filepath.ToSlash(line)
		if _, ok := files[rel]; !ok || seenInCommit[rel] {
			continue
		}
		seenInCommit[rel] = true
		cur = append(cur, rel)
	}
	flush()

	changes := map[string]int{}
	pairCounts := map[[2]string]int{}
	for _, commit := range commits {
		sort.Strings(commit)
		for _, rel := range commit {
			changes[rel]++
		}
		if len(commit) < 2 || len(commit) > 50 {
			continue
		}
		for i := 0; i < len(commit); i++ {
			for j := i + 1; j < len(commit); j++ {
				pairCounts[[2]string{commit[i], commit[j]}]++
			}
		}
	}
	rels := make([]string, 0, len(files))
	for rel := range files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	var edges []Edge
	pairs := make([][2]string, 0, len(pairCounts))
	for p := range pairCounts {
		pairs = append(pairs, p)
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i][0] != pairs[j][0] {
			return pairs[i][0] < pairs[j][0]
		}
		return pairs[i][1] < pairs[j][1]
	})
	for _, p := range pairs {
		count := pairCounts[p]
		maxChanges := changes[p[0]]
		if changes[p[1]] > maxChanges {
			maxChanges = changes[p[1]]
		}
		if maxChanges == 0 {
			continue
		}
		conf := float64(count) / float64(maxChanges)
		if conf < 0.2 {
			continue
		}
		from, to := files[p[0]].ref, files[p[1]].ref
		if from > to {
			from, to = to, from
		}
		edges = append(edges, Edge{
			FromRef: from, ToRef: to, Kind: "co_change", Weight: float64(count), Confidence: math.Round(conf*1000) / 1000,
			Evidence: map[string]any{"commits": count, "changes_from": changes[p[0]], "changes_to": changes[p[1]]},
		})
	}
	_ = rels
	return edges, true, nil
}
