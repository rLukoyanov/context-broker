package adapters

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const linearIssuesQuery = `{"query":"query ContextBrokerIssues { issues(first: 50) { nodes { id identifier title description url priority state { name } labels { nodes { name } } team { key } } } }"}`

func supportedAdapterType(t string) bool {
	switch t {
	case "http", "github", "jira", "linear", "sentry", "openspec":
		return true
	}
	return false
}

// skipItem reports provider items that are intentionally not imported as tasks.
// GitHub's issues endpoint returns pull requests too; they are not issues.
func (p *HTTPPoller) skipItem(raw any) bool {
	if p.cfg.Type != "github" {
		return false
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	pr, exists := m["pull_request"]
	return exists && pr != nil
}

func anyString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return ""
}

func toMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func toSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func nestedString(m map[string]any, path ...string) string {
	var cur any = m
	for _, key := range path {
		cm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = cm[key]
	}
	return anyString(cur)
}

// convertItem maps one provider payload into the normalized task map. For the
// generic "http" adapter it returns the raw item unchanged (FieldMap/Defaults
// are applied by mapItem afterwards).
func (p *HTTPPoller) convertItem(raw any) (map[string]any, error) {
	item, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("feed item is not an object")
	}
	switch p.cfg.Type {
	case "", "http", "openspec":
		return item, nil
	case "github":
		return convertGitHubIssue(item)
	case "jira":
		return convertJiraIssue(item)
	case "linear":
		return convertLinearIssue(item)
	case "sentry":
		return convertSentryIssue(item)
	}
	return nil, fmt.Errorf("unsupported adapter type %q", p.cfg.Type)
}

func convertGitHubIssue(m map[string]any) (map[string]any, error) {
	number := anyString(m["number"])
	repo := ""
	if repoURL := anyString(m["repository_url"]); repoURL != "" {
		if u, err := url.Parse(repoURL); err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) >= 2 {
				repo = parts[len(parts)-2] + "/" + parts[len(parts)-1]
			}
		}
	}
	htmlURL := anyString(m["html_url"])
	if repo == "" && htmlURL != "" {
		if u, err := url.Parse(htmlURL); err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) >= 2 {
				repo = parts[0] + "/" + parts[1]
			}
		}
	}
	externalID := ""
	switch {
	case repo != "" && number != "":
		externalID = repo + "#" + number
	case number != "":
		externalID = "#" + number
	default:
		externalID = anyString(m["id"])
	}
	labels := []string{}
	for _, rawLabel := range toSlice(m["labels"]) {
		if name := anyString(toMap(rawLabel)["name"]); name != "" {
			labels = append(labels, name)
		}
	}
	meta := map[string]any{"provider": "github", "labels": labels}
	if number != "" {
		meta["number"] = number
	}
	if state := anyString(m["state"]); state != "" {
		meta["state"] = state
	}
	if repo != "" {
		meta["repository"] = repo
	}
	if author := nestedString(m, "user", "login"); author != "" {
		meta["author"] = author
	}
	out := map[string]any{
		"external_id":  externalID,
		"title":        anyString(m["title"]),
		"external_url": htmlURL,
		"metadata":     meta,
	}
	if body := anyString(m["body"]); body != "" {
		out["goal"] = body
	}
	return out, nil
}

func convertJiraIssue(m map[string]any) (map[string]any, error) {
	fields := toMap(m["fields"])
	key := anyString(m["key"])
	externalURL := ""
	if self := anyString(m["self"]); self != "" && key != "" {
		if u, err := url.Parse(self); err == nil && u.Scheme != "" && u.Host != "" {
			externalURL = u.Scheme + "://" + u.Host + "/browse/" + key
		}
	}
	labels := []string{}
	for _, rawLabel := range toSlice(fields["labels"]) {
		if s := anyString(rawLabel); s != "" {
			labels = append(labels, s)
		}
	}
	priorityName := nestedString(fields, "priority", "name")
	meta := map[string]any{"provider": "jira", "labels": labels}
	if priorityName != "" {
		meta["priority"] = priorityName
	}
	if status := nestedString(fields, "status", "name"); status != "" {
		meta["status"] = status
	}
	if issueType := nestedString(fields, "issuetype", "name"); issueType != "" {
		meta["issue_type"] = issueType
	}
	if project := nestedString(fields, "project", "key"); project != "" {
		meta["project"] = project
	}
	if assignee := nestedString(fields, "assignee", "displayName"); assignee != "" {
		meta["assignee"] = assignee
	}
	out := map[string]any{
		"external_id":  key,
		"title":        anyString(fields["summary"]),
		"external_url": externalURL,
		"metadata":     meta,
	}
	if goal := jiraDescriptionText(fields["description"]); goal != "" {
		out["goal"] = goal
	}
	if p, ok := jiraPriority(priorityName); ok {
		out["priority"] = p
	}
	return out, nil
}

func jiraPriority(name string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "highest", "blocker", "critical":
		return 90, true
	case "high", "major":
		return 70, true
	case "medium", "normal":
		return 50, true
	case "low", "minor":
		return 30, true
	case "lowest", "trivial":
		return 10, true
	}
	return 0, false
}

// jiraDescriptionText extracts plain text from a Jira description, which can
// be either a plain string (Jira Server) or Atlassian Document Format (Cloud).
func jiraDescriptionText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		var b strings.Builder
		var walk func(any)
		walk = func(node any) {
			m, ok := node.(map[string]any)
			if !ok {
				if s, ok := node.(string); ok {
					b.WriteString(s)
				}
				return
			}
			if t := anyString(m["type"]); t == "text" {
				b.WriteString(anyString(m["text"]))
			}
			if t := anyString(m["type"]); t == "hardBreak" {
				b.WriteByte('\n')
			}
			for _, child := range toSlice(m["content"]) {
				walk(child)
			}
			if t := anyString(m["type"]); t == "paragraph" || t == "heading" || t == "listItem" || t == "codeBlock" {
				b.WriteByte('\n')
			}
		}
		walk(x)
		return strings.TrimSpace(b.String())
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s := jiraDescriptionText(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func convertLinearIssue(m map[string]any) (map[string]any, error) {
	identifier := anyString(m["identifier"])
	if identifier == "" {
		identifier = anyString(m["id"])
	}
	labels := []string{}
	for _, rawLabel := range toSlice(toMap(m["labels"])["nodes"]) {
		if name := anyString(toMap(rawLabel)["name"]); name != "" {
			labels = append(labels, name)
		}
	}
	meta := map[string]any{"provider": "linear", "labels": labels}
	if state := nestedString(m, "state", "name"); state != "" {
		meta["state"] = state
	}
	if team := nestedString(m, "team", "key"); team != "" {
		meta["team"] = team
	}
	out := map[string]any{
		"external_id":  identifier,
		"title":        anyString(m["title"]),
		"external_url": anyString(m["url"]),
		"metadata":     meta,
	}
	if desc := anyString(m["description"]); desc != "" {
		out["goal"] = desc
	}
	if rawPriority, ok := m["priority"]; ok {
		p := int(toFloat(rawPriority))
		if mapped, ok := linearPriority(p); ok {
			out["priority"] = mapped
			meta["priority"] = p
		}
	}
	return out, nil
}

func linearPriority(p int) (int, bool) {
	switch p {
	case 1:
		return 95, true
	case 2:
		return 80, true
	case 3:
		return 60, true
	case 4:
		return 40, true
	}
	return 0, false
}

func convertSentryIssue(m map[string]any) (map[string]any, error) {
	externalID := anyString(m["shortId"])
	if externalID == "" {
		externalID = anyString(m["id"])
	}
	if externalID == "" {
		externalID = anyString(m["groupId"])
	}
	level := strings.ToLower(anyString(m["level"]))
	meta := map[string]any{"provider": "sentry", "level": level}
	if status := anyString(m["status"]); status != "" {
		meta["status"] = status
	}
	if count := anyString(m["count"]); count != "" {
		meta["count"] = count
	}
	if first := anyString(m["firstSeen"]); first != "" {
		meta["first_seen"] = first
	}
	if last := anyString(m["lastSeen"]); last != "" {
		meta["last_seen"] = last
	}
	if project := anyString(toMap(m["project"])["slug"]); project != "" {
		meta["project"] = project
	}
	externalURL := anyString(m["permalink"])
	if externalURL == "" {
		externalURL = anyString(m["issueUrl"])
	}
	culprit := anyString(m["culprit"])
	value := nestedString(m, "metadata", "value")
	goalParts := []string{}
	if culprit != "" {
		goalParts = append(goalParts, culprit)
	}
	if value != "" {
		goalParts = append(goalParts, value)
	}
	out := map[string]any{
		"external_id":  externalID,
		"title":        anyString(m["title"]),
		"external_url": externalURL,
		"metadata":     meta,
	}
	if goal := strings.Join(goalParts, "\n"); goal != "" {
		out["goal"] = goal
	}
	if p, ok := sentryPriority(level); ok {
		out["priority"] = p
	}
	return out, nil
}

func sentryPriority(level string) (int, bool) {
	switch level {
	case "fatal":
		return 90, true
	case "error":
		return 75, true
	case "warning":
		return 50, true
	case "info":
		return 30, true
	case "debug":
		return 10, true
	}
	return 0, false
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	}
	return 0
}
