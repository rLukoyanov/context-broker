//go:build !cgo

package tsindex

const backendAvailable = false

// Analyze returns an empty result when tree-sitter (CGO) is unavailable.
func Analyze(files []File) Result {
	return Result{Files: map[string]FileResult{}}
}
