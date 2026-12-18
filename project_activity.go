package main

// A1-007: small, deterministic, per-project activity records and handoffs.
// No prompts, credentials, AI raw output or project file contents are stored.
import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const projectActivityMaxSize = 2 * 1024 * 1024

type projectActivityEntry struct {
	Time   string   `json:"time"`
	Kind   string   `json:"kind"`
	Status string   `json:"status,omitempty"`
	Model  string   `json:"model,omitempty"`
	TaskID string   `json:"taskId,omitempty"`
	Detail string   `json:"detail,omitempty"`
	Files  []string `json:"files,omitempty"`
}

func (a *App) projectActivityPath(project string) (string, error) {
	root, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(root, "activity", "history.jsonl")
}
func (a *App) appendProjectActivity(project string, e projectActivityEntry) error {
	path, err := a.projectActivityPath(project)
	if err != nil {
		return err
	}
	e.Time = time.Now().UTC().Format(time.RFC3339)
	if len(e.Detail) > 320 {
		e.Detail = e.Detail[:320]
	}
	if len(e.Files) > 80 {
		e.Files = e.Files[:80]
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	a.projectActivityMu.Lock()
	defer a.projectActivityMu.Unlock()
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if st, statErr := os.Stat(path); statErr == nil && st.Size()+int64(len(data)) > projectActivityMaxSize {
		older := path + ".1"
		_ = os.Remove(older)
		if err = os.Rename(path, older); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	cerr := f.Close()
	if err != nil {
		return err
	}
	return cerr
}
func (a *App) readProjectActivity(project string, limit int) ([]projectActivityEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	p, err := a.projectActivityPath(project)
	if err != nil {
		return nil, err
	}
	a.projectActivityMu.Lock()
	defer a.projectActivityMu.Unlock()
	files := []string{p + ".1", p}
	out := make([]projectActivityEntry, 0)
	for _, fpath := range files {
		f, openErr := os.Open(fpath)
		if errors.Is(openErr, os.ErrNotExist) {
			continue
		}
		if openErr != nil {
			return nil, openErr
		}
		r := bufio.NewReader(f)
		for {
			line, readErr := r.ReadBytes('\n')
			if len(line) > 0 {
				var e projectActivityEntry
				if json.Unmarshal(line, &e) == nil {
					out = append(out, e)
				}
			}
			if readErr != nil {
				if readErr != io.EOF {
					_ = f.Close()
					return nil, readErr
				}
				break
			}
		}
		_ = f.Close()
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}
func (a *App) projectHandoffText(project string, limit int) (string, error) {
	records, err := a.readProjectActivity(project, limit)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# AgentGO Project Handoff\n\nProject: %s\nGenerated: %s\n\n", project, time.Now().UTC().Format(time.RFC3339))
	b.WriteString("## Recent activity (oldest to newest)\n")
	if len(records) == 0 {
		b.WriteString("No activity recorded yet.\n")
	}
	for _, e := range records {
		fmt.Fprintf(&b, "- %s | %s", e.Time, e.Kind)
		if e.Status != "" {
			fmt.Fprintf(&b, " | %s", e.Status)
		}
		if e.Model != "" {
			fmt.Fprintf(&b, " | %s", e.Model)
		}
		if e.TaskID != "" {
			fmt.Fprintf(&b, " | task %s", e.TaskID)
		}
		if e.Detail != "" {
			fmt.Fprintf(&b, " | %s", strings.ReplaceAll(e.Detail, "\n", " "))
		}
		if len(e.Files) > 0 {
			fmt.Fprintf(&b, " | files: %s", strings.Join(e.Files, ", "))
		}
		b.WriteByte('\n')
	}
	b.WriteString("\nThese are concise activity records, not a complete transcript. Verify the current files before further edits.\n")
	return b.String(), nil
}
func (a *App) handleProjectHandoff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, err := a.requireActiveProject()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	limit := 30
	if r.URL.Query().Get("export") == "1" {
		limit = 400
	}
	content, err := a.projectHandoffText(project, limit)
	if err != nil {
		http.Error(w, "could not read activity", 500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if limit > 30 {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"AgentGO-Project-Context.md\"")
		_, _ = io.WriteString(w, content)
		return
	}
	writeJSON(w, 200, map[string]any{"project": project, "handoff": content})
}

// Record only mutations inside a project's normal editable projectwork tree;
// do not capture user content, project credentials, or unrelated file-manager data.
func (a *App) noteProjectworkMutation(workRel, operation string) {
	clean := filepath.ToSlash(filepath.Clean(workRel))
	parts := strings.SplitN(clean, "/", 4)
	if len(parts) != 4 || parts[0] != "projects" || parts[2] != "projectwork" || !isValidProjectName(parts[1]) {
		return
	}
	_ = a.appendProjectActivity(parts[1], projectActivityEntry{Kind: "file_" + operation, Status: "completed", Files: []string{parts[3]}})
}
func (a *App) noteAgenticExecution(project, taskID, status string, durationMillis int64, exitCode *int) {
	detail := fmt.Sprintf("command execution; duration %dms", durationMillis)
	if exitCode != nil {
		detail += fmt.Sprintf("; exit code %d", *exitCode)
	}
	if err := a.appendProjectActivity(project, projectActivityEntry{Kind: "agentic_execution", Status: status, TaskID: taskID, Detail: detail}); err != nil {
		a.logf("system", "warn", "Could not save Agentic execution activity: %v", err)
	}
}
