package domain

import (
	"fmt"
	"strings"
)

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

// RenderNextTaskText returns the model-visible compact text for a next_task result.
// The full structured payload stays in structuredContent; do not duplicate JSON here.
func RenderNextTaskText(result map[string]any) string {
	reasons := ""
	if arr, ok := result["reason_codes"].([]any); ok {
		parts := make([]string, 0, len(arr))
		for _, v := range arr {
			parts = append(parts, fmt.Sprint(v))
		}
		reasons = strings.Join(parts, ", ")
	} else if arr, ok := result["reason_codes"].([]string); ok {
		reasons = strings.Join(arr, ", ")
	}
	if result["result"] == "no_task" {
		if reasons == "" {
			reasons = "no reason"
		}
		retry := result["retry_after_ms"]
		if retry == nil {
			retry = 5000
		}
		return fmt.Sprintf("No task available (%s). Retry after %v ms.", reasons, retry)
	}
	task := asMap(result["task"])
	lease := asMap(result["lease"])
	delta := asMap(result["context_delta"])
	lines := []string{
		fmt.Sprintf(`Task %v "%v". Lease %v (fencing_token %v, expires_at %v).`,
			task["id"], task["title"], lease["id"], lease["fencing_token"], lease["expires_at"]),
	}
	if goal, ok := task["goal"].(string); ok && goal != "" {
		lines = append(lines, "Goal: "+goal)
	}
	if ac := asSlice(task["acceptance_criteria"]); len(ac) > 0 {
		parts := make([]string, 0, len(ac))
		for _, v := range ac {
			parts = append(parts, fmt.Sprint(v))
		}
		lines = append(lines, "Acceptance: "+strings.Join(parts, "; "))
	}
	if available := asSlice(delta["already_available"]); len(available) > 0 {
		parts := make([]string, 0, len(available))
		for _, v := range available {
			a := asMap(v)
			parts = append(parts, fmt.Sprintf("%v@%v", a["ref"], a["version"]))
		}
		lines = append(lines, "Already in context (do not reload): "+strings.Join(parts, ", "))
	}
	if mustRead := asSlice(delta["must_read"]); len(mustRead) > 0 {
		parts := make([]string, 0, len(mustRead))
		for _, v := range mustRead {
			a := asMap(v)
			parts = append(parts, fmt.Sprintf("%v@%v (%v tokens)", a["ref"], a["version"], a["tokens"]))
		}
		lines = append(lines, "Must read: "+strings.Join(parts, ", "))
	}
	if mustRefresh := asSlice(delta["must_refresh"]); len(mustRefresh) > 0 {
		parts := make([]string, 0, len(mustRefresh))
		for _, v := range mustRefresh {
			a := asMap(v)
			parts = append(parts, fmt.Sprintf("%v (%v -> %v)", a["ref"], a["from_version"], a["to_version"]))
		}
		lines = append(lines, "Must refresh: "+strings.Join(parts, ", "))
	}
	if shouldRead := asSlice(delta["should_read"]); len(shouldRead) > 0 {
		parts := make([]string, 0, len(shouldRead))
		for _, v := range shouldRead {
			a := asMap(v)
			parts = append(parts, fmt.Sprintf("%v@%v", a["ref"], a["version"]))
		}
		lines = append(lines, "Should read: "+strings.Join(parts, ", "))
	}
	if optional := asSlice(delta["optional"]); len(optional) > 0 {
		parts := make([]string, 0, len(optional))
		for _, v := range optional {
			a := asMap(v)
			parts = append(parts, fmt.Sprintf("%v@%v", a["ref"], a["version"]))
		}
		lines = append(lines, "Optional: "+strings.Join(parts, ", "))
	}
	lines = append(lines, fmt.Sprintf(`Finish with complete_task(lease_id="%v", fencing_token=%v, summary="...", verification={"checks":[...]}). Renew the lease before it expires if needed.`,
		lease["id"], lease["fencing_token"]))
	return strings.Join(lines, "\n")
}
