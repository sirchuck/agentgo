package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type cmmActivityQuery struct {
	Kind   string
	Q      string
	Action string
	Result string
	Limit  int
	Cursor string
}
type cmmActivityPage struct {
	Entries    []json.RawMessage   `json:"entries"`
	NextCursor string              `json:"nextCursor"`
	HasMore    bool                `json:"hasMore"`
	Settings   cmmActivitySettings `json:"settings"`
}
type cmmActivityCursor struct {
	Version int    `json:"v"`
	Project string `json:"p"`
	Kind    string `json:"k"`
	Q       string `json:"q"`
	Action  string `json:"a"`
	Result  string `json:"r"`
	Before  string `json:"b"`
	Skip    int    `json:"n"`
}
type cmmLogSegment struct {
	section string
	root    *os.Root
	segment cmmStoredSegment
}

// The cap is shared by activity and detailed diagnostics. Expiry is per stream;
// oldest remaining segments are removed first if their combined size is full.
// Callers hold cmmStorageMu. Backups and settings are never opened here.
func (a *App) cmmPruneLogsLocked(project string, settings cmmActivitySettings, incoming int64) error {
	if err := cmmValidateActivitySettings(settings); err != nil {
		return err
	}
	maxBytes := int64(settings.MaxMB) << 20
	if incoming > maxBytes {
		return errors.New("Computer Management log record exceeds the storage limit")
	}
	all := []cmmLogSegment{}
	roots := []*os.Root{}
	defer func() {
		for _, root := range roots {
			root.Close()
		}
	}()
	total := incoming
	for _, section := range []string{"activity", "diagnostics"} {
		root, err := a.cmmStorageRootMode(project, section, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.New("could not open Computer Management log storage")
		}
		roots = append(roots, root)
		segments, err := cmmAuditSegments(root)
		if err != nil {
			return err
		}
		days := settings.RetentionDays
		if section == "diagnostics" {
			days = settings.DiagnosticRetentionDays
		}
		cutoff := time.Now().UTC().AddDate(0, 0, -days)
		for _, segment := range segments {
			if segment.size > cmmMaxLogSegmentBytes {
				return errors.New("Computer Management log segment exceeds its size limit")
			}
			if segment.modified.Before(cutoff) {
				if err = root.Remove(segment.name); err != nil {
					return err
				}
				continue
			}
			total += segment.size
			all = append(all, cmmLogSegment{section, root, segment})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].segment.modified.Equal(all[j].segment.modified) {
			return all[i].section+all[i].segment.name < all[j].section+all[j].segment.name
		}
		return all[i].segment.modified.Before(all[j].segment.modified)
	})
	for _, item := range all {
		if total <= maxBytes {
			break
		}
		if err := item.root.Remove(item.segment.name); err != nil {
			return err
		}
		total -= item.segment.size
	}
	return nil
}
func (a *App) cmmAppendLogLocked(project, section string, record []byte, settings cmmActivitySettings) error {
	if section != "activity" && section != "diagnostics" {
		return errors.New("invalid Computer Management log kind")
	}
	if len(record) > 60<<10 {
		return errors.New("Computer Management log record exceeds its 60 KiB limit")
	}
	root, err := a.cmmStorageRoot(project, section)
	if err != nil {
		return errors.New("could not open Computer Management log storage")
	}
	defer root.Close()
	if err = a.cmmPruneLogsLocked(project, settings, int64(len(record))); err != nil {
		return err
	}
	name := "current.jsonl"
	if info, statErr := root.Lstat(name); statErr == nil {
		if !info.Mode().IsRegular() || info.Size() > cmmMaxLogSegmentBytes {
			return errors.New("Computer Management log destination is invalid")
		}
		created, timeErr := cmmAuditSegmentTime(root, name, info.ModTime())
		if timeErr != nil {
			return timeErr
		}
		if info.Size()+int64(len(record)) > int64(settings.SegmentMB)<<20 || created.UTC().Format("2006-01-02") != time.Now().UTC().Format("2006-01-02") {
			id, idErr := newActiveSessionID()
			if idErr != nil {
				return idErr
			}
			archive := "audit-" + time.Now().UTC().Format("20060102T150405.000000000") + "-" + id + ".jsonl"
			source, openErr := root.Open(name)
			if openErr != nil {
				return openErr
			}
			dest, openErr := root.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if openErr != nil {
				source.Close()
				return openErr
			}
			count, copyErr := io.Copy(dest, io.LimitReader(source, cmmMaxLogSegmentBytes+1))
			source.Close()
			if copyErr == nil && count != info.Size() {
				copyErr = errors.New("log segment changed during rotation")
			}
			if copyErr == nil {
				copyErr = dest.Sync()
			}
			closeErr := dest.Close()
			if copyErr != nil || closeErr != nil {
				_ = root.Remove(archive)
				return errors.New("could not rotate Computer Management logs")
			}
			if err = root.Remove(name); err != nil {
				return err
			}
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("could not write Computer Management log")
	}
	_, err = file.Write(record)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func cmmNormalizeActivityQuery(q cmmActivityQuery) (cmmActivityQuery, error) {
	if q.Kind == "" {
		q.Kind = "activity"
	}
	if q.Kind != "activity" && q.Kind != "diagnostics" {
		return q, errors.New("choose activity or diagnostics history")
	}
	q.Q = strings.TrimSpace(q.Q)
	q.Action = strings.TrimSpace(q.Action)
	q.Result = strings.TrimSpace(q.Result)
	if len(q.Q) > 256 || len(q.Action) > 80 || len(q.Result) > 160 || len(q.Cursor) > 4096 {
		return q, errors.New("history search is too long")
	}
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Limit < 1 || q.Limit > 100 {
		return q, errors.New("choose a history page from 1 to 100 records")
	}
	return q, nil
}
func cmmReadActivityCursor(project string, q cmmActivityQuery) (cmmActivityCursor, error) {
	cursor := cmmActivityCursor{}
	if q.Cursor == "" {
		return cursor, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	if err != nil || len(raw) > 3072 {
		return cursor, errors.New("invalid activity cursor; refresh the first page")
	}
	if cmmDecodeStrictActivityJSON(raw, &cursor) != nil || cursor.Version != 1 || cursor.Project != project || cursor.Kind != q.Kind || cursor.Q != q.Q || cursor.Action != q.Action || cursor.Result != q.Result || cursor.Skip < 1 || cursor.Skip > 1000000 {
		return cursor, errors.New("history cursor does not match this project or search; refresh the first page")
	}
	if _, err = time.Parse(time.RFC3339Nano, cursor.Before); err != nil {
		return cursor, errors.New("invalid history cursor timestamp")
	}
	return cursor, nil
}

// Search decoded text as well as field names. JSON escaping must not prevent
// finding a displayed path containing an ampersand, quotes, or angle brackets.
func cmmActivityTextContains(raw []byte, search string) bool {
	if search == "" || strings.Contains(strings.ToLower(string(raw)), search) {
		return true
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	var visit func(any, int) bool
	visit = func(value any, depth int) bool {
		if depth > 12 {
			return false
		}
		switch v := value.(type) {
		case string:
			return strings.Contains(strings.ToLower(v), search)
		case []any:
			for _, child := range v {
				if visit(child, depth+1) {
					return true
				}
			}
		case map[string]any:
			for key, child := range v {
				if strings.Contains(strings.ToLower(key), search) || visit(child, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return visit(value, 0)
}

// Logs are append-only between rotation. Capture sizes and pin current.jsonl
// under the storage lock, then search outside it so large history searches do
// not hold up a command's completion log or Emergency Stop.
func (a *App) cmmReadActivity(project string, query cmmActivityQuery) (cmmActivityPage, error) {
	return a.cmmReadActivityContext(context.Background(), project, query)
}
func (a *App) cmmReadActivityContext(ctx context.Context, project string, query cmmActivityQuery) (cmmActivityPage, error) {
	page := cmmActivityPage{Entries: []json.RawMessage{}}
	if err := ctx.Err(); err != nil {
		return page, err
	}
	q, err := cmmNormalizeActivityQuery(query)
	if err != nil {
		return page, err
	}
	cursor, err := cmmReadActivityCursor(project, q)
	if err != nil {
		return page, err
	}
	cmmStorageMu.Lock()
	settings, err := a.cmmLoadActivitySettings(project)
	if err == nil {
		err = a.cmmPruneLogsLocked(project, settings, 0)
	}
	if err != nil {
		cmmStorageMu.Unlock()
		return page, err
	}
	page.Settings = settings
	root, err := a.cmmStorageRootMode(project, q.Kind, false)
	if errors.Is(err, os.ErrNotExist) {
		cmmStorageMu.Unlock()
		return page, nil
	}
	if err != nil {
		cmmStorageMu.Unlock()
		return page, err
	}
	segments, err := cmmAuditSegments(root)
	if err != nil {
		root.Close()
		cmmStorageMu.Unlock()
		return page, err
	}
	var current *os.File
	for _, segment := range segments {
		if segment.name == "current.jsonl" {
			current, err = root.Open(segment.name)
			break
		}
	}
	cmmStorageMu.Unlock()
	defer root.Close()
	if current != nil {
		defer current.Close()
	}
	if err != nil {
		return page, err
	}
	before, _ := time.Parse(time.RFC3339Nano, cursor.Before)
	skip := cursor.Skip
	lastTime := time.Time{}
	lastTimestamp := ""
	lastCount := 0
	search := strings.ToLower(q.Q)
	for i := len(segments) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		segment := segments[i]
		if segment.size > cmmMaxLogSegmentBytes {
			return page, errors.New("Computer Management history segment is too large")
		}
		file := current
		if segment.name != "current.jsonl" {
			file, err = root.Open(segment.name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			} // Concurrent retention removed an older archive.
			if err != nil {
				return page, err
			}
		}
		if file == nil {
			return page, errors.New("Computer Management log snapshot changed; refresh history")
		}
		raw, readErr := io.ReadAll(io.LimitReader(file, segment.size+1))
		if segment.name != "current.jsonl" {
			file.Close()
		}
		if readErr != nil {
			return page, readErr
		}
		// New lines appended to current.jsonl after the snapshot are excluded.
		if int64(len(raw)) > segment.size {
			raw = raw[:segment.size]
		}
		if int64(len(raw)) != segment.size || len(raw) > 0 && raw[len(raw)-1] != '\n' {
			return page, errors.New("Computer Management history is incomplete; no operation will be replayed")
		}
		lines := bytes.Split(raw, []byte{'\n'})
		for j := len(lines) - 1; j >= 0; j-- {
			if j%32 == 0 {
				if err := ctx.Err(); err != nil {
					return page, err
				}
			}
			row := lines[j]
			if len(row) == 0 {
				continue
			}
			if len(row) > 60<<10 {
				return page, errors.New("Computer Management history record exceeds its size limit")
			}
			var metadata struct {
				Timestamp string `json:"timestamp"`
				Action    string `json:"action"`
				Stage     string `json:"stage"`
				Result    string `json:"result"`
			}
			if json.Unmarshal(row, &metadata) != nil {
				return page, errors.New("Computer Management history contains an invalid record")
			}
			at, parseErr := time.Parse(time.RFC3339Nano, metadata.Timestamp)
			if parseErr != nil {
				return page, errors.New("Computer Management history timestamp is invalid")
			}
			action := metadata.Action
			if q.Kind == "diagnostics" {
				action = metadata.Stage
			}
			if q.Action != "" && !strings.EqualFold(q.Action, action) || q.Result != "" && !strings.EqualFold(q.Result, metadata.Result) || !cmmActivityTextContains(row, search) {
				continue
			}
			if !before.IsZero() {
				if at.After(before) {
					continue
				}
				if at.Equal(before) && skip > 0 {
					skip--
					continue
				}
			}
			if len(page.Entries) == q.Limit {
				page.HasMore = true
				break
			}
			page.Entries = append(page.Entries, append(json.RawMessage{}, row...))
			if at.Equal(lastTime) {
				lastCount++
			} else {
				lastTime = at
				lastTimestamp = metadata.Timestamp
				lastCount = 1
				if at.Equal(before) {
					lastCount += cursor.Skip
				}
			}
		}
		if page.HasMore {
			break
		}
	}
	if page.HasMore && len(page.Entries) > 0 {
		next := cmmActivityCursor{Version: 1, Project: project, Kind: q.Kind, Q: q.Q, Action: q.Action, Result: q.Result, Before: lastTimestamp, Skip: lastCount}
		raw, _ := json.Marshal(next)
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, nil
}
func (a *App) handleComputerManagementActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	params := r.URL.Query()
	for _, values := range params {
		if len(values) != 1 {
			http.Error(w, "Send each history option once", 400)
			return
		}
	}
	export := params.Get("export")
	if export != "" && export != "jsonl" {
		http.Error(w, "Choose JSONL for history export", 400)
		return
	}
	query := cmmActivityQuery{Kind: params.Get("kind"), Q: params.Get("q"), Action: params.Get("action"), Result: params.Get("result"), Cursor: params.Get("cursor")}
	if raw := params.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			http.Error(w, "Invalid history page size", 400)
			return
		}
		query.Limit = value
	}
	var err error
	query, err = cmmNormalizeActivityQuery(query)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	project, lease, ok := a.cmmActivityRequestIdentity(w, r, params.Get("project"), params.Get("generation"))
	if !ok {
		return
	}
	if _, err = cmmReadActivityCursor(project, query); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	page, err := a.cmmReadActivityContext(r.Context(), project, query)
	if err != nil {
		http.Error(w, "Could not read Computer Management history; no operation was retried", 500)
		return
	}
	if !a.cmmActivityIdentityCurrent(project, lease, params.Get("generation")) {
		http.Error(w, "The active project or browser session changed; reopen Computer Management", 409)
		return
	}
	if export == "jsonl" {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"AgentGO-CMM-"+query.Kind+".jsonl\"")
		w.Header().Set("X-CMM-Next-Cursor", page.NextCursor)
		w.Header().Set("X-CMM-Has-More", strconv.FormatBool(page.HasMore))
		for _, row := range page.Entries {
			_, _ = w.Write(row)
			_, _ = w.Write([]byte{'\n'})
		}
		return
	}
	retention := page.Settings.RetentionDays
	if query.Kind == "diagnostics" {
		retention = page.Settings.DiagnosticRetentionDays
	}
	writeJSON(w, 200, map[string]any{"ok": true, "project": project, "entries": page.Entries, "nextCursor": page.NextCursor, "hasMore": page.HasMore, "settings": page.Settings, "retentionDays": retention, "maxBytes": int64(page.Settings.MaxMB) << 20, "backupDirectory": filepath.Join("computer-management", "backups"), "backupMaxBytes": cmmBackupMaxBytes})
}
