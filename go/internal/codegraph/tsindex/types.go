// Package tsindex extracts lightweight symbol definitions and identifier
// references from source files with tree-sitter grammars.
//
// It is intentionally focused: no type resolution, no cross-file linking.
// The caller (internal/codegraph) resolves references to definitions and
// turns them into semantic `reference` graph edges.
//
// Tree-sitter is CGO-based. When the service is built with CGO_ENABLED=0 the
// !cgo stub returns an empty Available=false result, so the rest of the
// code graph (regex imports, test names, git co-change) keeps working.
package tsindex

// File is one source file to analyze.
type File struct {
	Rel     string
	Ext     string // lowercase extension with dot, e.g. ".go"
	Content string
}

// Definition is a symbol definition found in a file.
type Definition struct {
	Name     string
	Exported bool
}

// FileResult is the extraction result for one file.
type FileResult struct {
	Language    string // language family: go, python, js, java
	Definitions []Definition
	References  map[string]int // symbol name -> reference count in this file
}

// Result is the combined extraction result for all files.
type Result struct {
	Available bool
	Files     map[string]FileResult
	Symbols   int // total extracted definitions (per file)
}

// Available reports whether the tree-sitter backend was compiled in (CGO).
func Available() bool {
	return backendAvailable
}
