package adapters

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/context-broker/context-broker/internal/service"
)

var (
	openSpecTaskRe   = regexp.MustCompile(`^\s*[-*]\s+\[([ xX])\]\s+(.*)$`)
	openSpecNumberRe = regexp.MustCompile(`^(\d+(?:\.\d+)*)\.?\s+(.*)$`)
)

// OpenSpecPoller reads tasks from a local OpenSpec project:
// <path>/openspec/changes/<change>/tasks.md (or <path>/changes/... when the
// path already points at the openspec directory). Only unchecked "- [ ]"
// checkboxes become tasks; section headings become part of the task goal and
// metadata, and proposal.md is attached as context.
type OpenSpecPoller struct {
	cfg         HTTPConfig
	svc         *service.Service
	workspaceID string
	mapper      *HTTPPoller
}

// NewOpenSpecPollerForWorkspace builds a poller for a local OpenSpec project.
func NewOpenSpecPollerForWorkspace(svc *service.Service, cfg HTTPConfig, workspaceID string) (*OpenSpecPoller, error) {
	if svc == nil {
		return nil, fmt.Errorf("adapter %q: service is required", cfg.Name)
	}
	normalized, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	if workspaceID == "" {
		workspaceID = svc.Cfg.WorkspaceID
	}
	// The mapper reuses HTTPPoller's defaults/field_map/upsert item pipeline;
	// force type http so convertItem treats our normalized item as generic.
	mapperCfg := normalized
	mapperCfg.Type = "http"
	mapper := &HTTPPoller{cfg: mapperCfg, svc: svc, workspaceID: workspaceID}
	return &OpenSpecPoller{cfg: normalized, svc: svc, workspaceID: workspaceID, mapper: mapper}, nil
}

// Name implements Source.
func (p *OpenSpecPoller) Name() string { return p.cfg.Name }

// Config returns the normalized adapter config.
func (p *OpenSpecPoller) Config() HTTPConfig { return p.cfg }

// PollOnce scans the OpenSpec changes directory and upserts unchecked tasks.
func (p *OpenSpecPoller) PollOnce(ctx context.Context) (PollResult, error) {
	var res PollResult
	items, err := collectOpenSpecTasks(p.cfg.Path)
	if err != nil {
		return res, err
	}
	res.Fetched = len(items)
	workspaceID := p.workspaceID
	if workspaceID == "" {
		workspaceID = p.svc.Cfg.WorkspaceID
	}
	for _, raw := range items {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		input, err := p.mapper.mapItem(raw)
		if err != nil {
			res.Failed++
			continue
		}
		_, action, err := p.svc.UpsertExternalTask(ctx, workspaceID, input)
		if err != nil {
			res.Failed++
			continue
		}
		switch action {
		case "created":
			res.Created++
		case "updated":
			res.Updated++
		default:
			res.Unchanged++
		}
	}
	return res, nil
}

var _ Source = (*OpenSpecPoller)(nil)

// resolveOpenSpecChangesDir accepts either the project root (containing
// openspec/changes) or the openspec directory itself (containing changes).
func resolveOpenSpecChangesDir(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("openspec path is required")
	}
	candidates := []string{
		filepath.Join(path, "openspec", "changes"),
		filepath.Join(path, "changes"),
	}
	if filepath.Base(filepath.Clean(path)) == "changes" {
		candidates = append([]string{path}, candidates...)
	}
	for _, dir := range candidates {
		info, err := os.Stat(dir)
		if err == nil && info.IsDir() {
			return dir, nil
		}
	}
	return "", fmt.Errorf("openspec changes directory not found under %q (expected <path>/openspec/changes or <path>/changes)", path)
}

func collectOpenSpecTasks(path string) ([]map[string]any, error) {
	changesDir, err := resolveOpenSpecChangesDir(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(changesDir)
	if err != nil {
		return nil, fmt.Errorf("read openspec changes: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "archive" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	items := []map[string]any{}
	for _, change := range names {
		changeDir := filepath.Join(changesDir, change)
		tasksFile := filepath.Join(changeDir, "tasks.md")
		f, err := os.Open(tasksFile)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("open %s: %w", tasksFile, err)
		}
		contextText := openSpecChangeContext(changeDir)
		section := ""
		lineNo := 0
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			lineNo++
			line := strings.TrimSpace(scanner.Text())
			if strings.HasPrefix(line, "#") {
				section = strings.TrimSpace(strings.TrimLeft(line, "#"))
				continue
			}
			m := openSpecTaskRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			// Checked tasks ("[x]"/"[X]") stay in OpenSpec only: importing
			// only open tasks keeps repeated polls idempotent and never
			// revives tasks that are already checked off upstream.
			if strings.EqualFold(m[1], "x") {
				continue
			}
			text := strings.TrimSpace(m[2])
			if text == "" {
				continue
			}
			taskNum := ""
			if nm := openSpecNumberRe.FindStringSubmatch(text); nm != nil {
				taskNum = nm[1]
				text = strings.TrimSpace(nm[2])
			}
			idPart := taskNum
			if idPart == "" {
				idPart = fmt.Sprintf("line%d", lineNo)
			}
			goalParts := []string{fmt.Sprintf("OpenSpec change: %s", change)}
			if section != "" {
				goalParts = append(goalParts, "Section: "+section)
			}
			goalParts = append(goalParts, text)
			if contextText != "" {
				goalParts = append(goalParts, "Context:\n"+contextText)
			}
			meta := map[string]any{
				"openspec_change":  change,
				"openspec_section": section,
				"openspec_task":    taskNum,
				"openspec_file":    filepath.ToSlash(filepath.Join(change, "tasks.md")),
			}
			items = append(items, map[string]any{
				"external_id": fmt.Sprintf("%s:%s", change, idPart),
				"title":       text,
				"goal":        strings.Join(goalParts, "\n\n"),
				"metadata":    meta,
			})
		}
		scanErr := scanner.Err()
		_ = f.Close()
		if scanErr != nil {
			return nil, fmt.Errorf("read %s: %w", tasksFile, scanErr)
		}
	}
	return items, nil
}

// openSpecChangeContext returns a bounded context excerpt from proposal.md
// (falling back to design.md) so imported tasks carry the change intent.
func openSpecChangeContext(changeDir string) string {
	const maxBytes = 6000
	const maxRunes = 1600
	for _, name := range []string{"proposal.md", "design.md"} {
		data, err := os.ReadFile(filepath.Join(changeDir, name))
		if err != nil || len(data) == 0 {
			continue
		}
		if len(data) > maxBytes {
			data = data[:maxBytes]
		}
		text := strings.TrimSpace(string(data))
		r := []rune(text)
		if len(r) > maxRunes {
			text = string(r[:maxRunes]) + "…"
		}
		if text != "" {
			return text
		}
	}
	return ""
}
