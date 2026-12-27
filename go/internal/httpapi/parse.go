package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
	"github.com/context-broker/context-broker/internal/service"
)

const maxBodyBytes = 2 << 20

type ctxKey string

const authCtxKey ctxKey = "auth"
const requestIDCtxKey ctxKey = "request_id"

type validationIssue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
	Code    string `json:"code"`
}

func validationFailed(issues []validationIssue) *apperr.Error {
	list := make([]any, 0, len(issues))
	for _, i := range issues {
		list = append(list, map[string]any{"path": i.Path, "message": i.Message, "code": i.Code})
	}
	return apperr.New("VALIDATION_ERROR", "Request validation failed", http.StatusUnprocessableEntity, map[string]any{"issues": list}, false)
}

func issue(path, message string) validationIssue {
	return validationIssue{Path: path, Message: message, Code: "custom"}
}

// decodeStrict reads a JSON object body (max 2MB), rejects unknown fields and
// trailing data, and returns the raw field map so handlers can detect missing
// required fields. An empty body is treated as {} like the reference server.
func decodeStrict(r *http.Request, dst any) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, apperr.Invalid("Failed to read request body")
	}
	if len(body) > maxBodyBytes {
		return nil, apperr.New("INVALID_REQUEST", "Request body is too large", 413, nil, false)
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return map[string]json.RawMessage{}, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil || fields == nil {
		return nil, apperr.Invalid("Request body is not valid JSON")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		msg := err.Error()
		path := ""
		if strings.HasPrefix(msg, "json: unknown field ") {
			path = strings.Trim(strings.TrimPrefix(msg, "json: unknown field "), `"`)
		}
		return nil, validationFailed([]validationIssue{issue(path, msg)})
	}
	if dec.More() {
		return nil, apperr.Invalid("Request body is not valid JSON")
	}
	return fields, nil
}

func hasField(fields map[string]json.RawMessage, key string) bool {
	_, ok := fields[key]
	return ok
}

func rawIsNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

// Flexible scalar/pointer helpers used by validators.
func validInt(v int, min, max int) bool { return v >= min && v <= max }
func validFloat(v float64, min, max float64) bool {
	return v >= min && v <= max
}
func validLen(s string, min, max int) bool {
	n := len([]rune(s))
	return n >= min && n <= max
}
func validSliceLen[T any](s []T, min, max int) bool {
	n := len(s)
	return n >= min && n <= max
}

func validateVerificationPolicy(v domain.VerificationPolicy, path string, issues *[]validationIssue) {
	switch v.Mode {
	case "evidence", "external", "manual":
	case "":
		*issues = append(*issues, issue(path+".mode", "mode is required"))
	default:
		*issues = append(*issues, issue(path+".mode", "invalid verification mode"))
	}
	if len(v.RequiredEvidence) > 20 {
		*issues = append(*issues, issue(path+".required_evidence", "too many required_evidence items"))
	}
	if v.Mode == "evidence" && len(v.RequiredEvidence) == 0 {
		*issues = append(*issues, issue(path+".required_evidence", "required_evidence must contain at least one item when mode=evidence"))
	}
	for _, item := range v.RequiredEvidence {
		if strings.TrimSpace(item) == "" {
			*issues = append(*issues, issue(path+".required_evidence", "required_evidence items must be non-empty"))
		}
	}
}

func validateContextNeeds(needs []domain.ContextNeed, path string, issues *[]validationIssue) {
	if len(needs) > 200 {
		*issues = append(*issues, issue(path, "at most 200 context_needs are allowed"))
	}
	for i, n := range needs {
		p := fmt.Sprintf("%s[%d]", path, i)
		if n.ArtifactID == "" && n.Ref == "" {
			*issues = append(*issues, issue(p, "artifact_id or ref is required"))
		}
		if n.Necessity != "" && n.Necessity != "must" && n.Necessity != "should" && n.Necessity != "may" {
			*issues = append(*issues, issue(p+".necessity", "invalid necessity"))
		}
		if n.Operation != "" && n.Operation != "read" && n.Operation != "edit" && n.Operation != "create" && n.Operation != "delete" && n.Operation != "test" {
			*issues = append(*issues, issue(p+".operation", "invalid operation"))
		}
		if n.Weight < 0 || n.Weight > 10 {
			*issues = append(*issues, issue(p+".weight", "weight must be between 0 and 10"))
		}
		if n.Confidence < 0 || n.Confidence > 1 {
			*issues = append(*issues, issue(p+".confidence", "confidence must be between 0 and 1"))
		}
		if len([]rune(n.Reason)) > 500 {
			*issues = append(*issues, issue(p+".reason", "reason too long"))
		}
	}
}

func validateChecks(checks []domain.VerificationCheck, path string, issues *[]validationIssue) {
	if len(checks) > 50 {
		*issues = append(*issues, issue(path, "at most 50 checks are allowed"))
	}
	for i, c := range checks {
		p := fmt.Sprintf("%s[%d]", path, i)
		if !validLen(c.Name, 1, 200) {
			*issues = append(*issues, issue(p+".name", "name must be 1..200 chars"))
		}
		if !validLen(c.Type, 1, 100) {
			*issues = append(*issues, issue(p+".type", "type must be 1..100 chars"))
		}
		if c.Status != "passed" && c.Status != "failed" {
			*issues = append(*issues, issue(p+".status", "status must be passed or failed"))
		}
		if len([]rune(c.EvidenceRef)) > 1000 {
			*issues = append(*issues, issue(p+".evidence_ref", "evidence_ref too long"))
		}
	}
}

func validateUsage(u domain.UsageInput, path string, issues *[]validationIssue) {
	if u.UncachedInputTokens < 0 {
		*issues = append(*issues, issue(path+".uncached_input_tokens", "must be >= 0"))
	}
	if u.CacheReadInputTokens < 0 {
		*issues = append(*issues, issue(path+".cache_read_input_tokens", "must be >= 0"))
	}
	if u.CacheWriteInputTokens < 0 {
		*issues = append(*issues, issue(path+".cache_write_input_tokens", "must be >= 0"))
	}
	if u.OutputTokens < 0 {
		*issues = append(*issues, issue(path+".output_tokens", "must be >= 0"))
	}
	if len(u.Provider) > 100 {
		*issues = append(*issues, issue(path+".provider", "provider too long"))
	}
	if len(u.Model) > 200 {
		*issues = append(*issues, issue(path+".model", "model too long"))
	}
}

func parseTimestampField(raw string, path string, issues *[]validationIssue) *time.Time {
	if raw == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		*issues = append(*issues, issue(path, "must be a valid ISO 8601 timestamp"))
		return nil
	}
	u := t.UTC()
	return &u
}

func ensureNoIssues(issues []validationIssue) error {
	if len(issues) > 0 {
		return validationFailed(issues)
	}
	return nil
}

func authFrom(ctx context.Context) *service.Auth {
	a, _ := ctx.Value(authCtxKey).(*service.Auth)
	return a
}
