package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// The persistent Work Mode session is a project-local UI checkpoint, not a task
// scheduler or an authentication credential. Only the current browser lease
// may write it. Agentic execution retains its own authoritative state.
const workModeLockFilename = ".work-mode-session.json"
const workModeLockMaxBytes = 64 << 20
const workModeLockReplyMaxBytes = 12 << 20

type workModeLockState struct {
	ThreeDMode         bool              `json:"threeDMode,omitempty"`
	Tabs               []json.RawMessage `json:"tabs"`
	ActiveTabID        string            `json:"activeTabId"`
	NextTabNumber      int               `json:"nextTabNumber"`
	Open               bool              `json:"open"`
	Whiteboard         json.RawMessage   `json:"whiteboard,omitempty"`
	OpenedFiles        json.RawMessage   `json:"openedFiles,omitempty"`
	ExpandedFolders    []string          `json:"expandedFolders,omitempty"`
	PersistentRevision string            `json:"persistentRevision,omitempty"`
}
type workModeLockTabIdentity struct {
	ID               string `json:"id"`
	PendingRequestID string `json:"pendingRequestId,omitempty"`
}
type workModeLockedReply struct {
	Status   int             `json:"status"`
	Response json.RawMessage `json:"response,omitempty"`
}
type workModeLockFile struct {
	Version    int                            `json:"version"`
	Project    string                         `json:"project"`
	Generation string                         `json:"generation"`
	UpdatedAt  string                         `json:"updatedAt"`
	BuilderIDs []string                       `json:"builderIds"`
	ObserverID string                         `json:"observerId"`
	State      workModeLockState              `json:"state"`
	Replies    map[string]workModeLockedReply `json:"replies,omitempty"`
}
type workModeLockRequest struct {
	Project           string            `json:"project"`
	Action            string            `json:"action"`
	Generation        string            `json:"generation,omitempty"`
	ExpectedUpdatedAt string            `json:"expectedUpdatedAt,omitempty"`
	State             workModeLockState `json:"state"`
}

func workModeLockPath(root, project string) (string, error) {
	if !isValidProjectName(project) {
		return "", errors.New("invalid project name")
	}
	return safeJoin(root, "projects", project, workModeLockFilename)
}
func readWorkModeLock(root, project string) (*workModeLockFile, error) {
	target, err := workModeLockPath(root, project)
	if err != nil {
		return nil, err
	}
	if err = rejectSymlinkPath(root, target); err != nil {
		return nil, err
	}
	f, err := os.Open(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > workModeLockMaxBytes {
		return nil, errors.New("invalid saved Work Mode session file")
	}
	data, err := io.ReadAll(io.LimitReader(f, workModeLockMaxBytes+1))
	if err != nil {
		return nil, err
	}
	var saved workModeLockFile
	if err = json.Unmarshal(data, &saved); err != nil {
		return nil, err
	}
	if saved.Version != 1 || saved.Project != project || saved.Generation == "" {
		return nil, errors.New("invalid saved Work Mode session")
	}
	if _, err = validateWorkModeLockState(saved.State); err != nil {
		return nil, err
	}
	return &saved, nil
}
func validateWorkModeLockState(state workModeLockState) (map[string]bool, error) {
	if len(state.Tabs) == 0 || len(state.Tabs) > 100 {
		return nil, errors.New("session must contain 1–100 conversation tabs")
	}
	ids := map[string]bool{}
	pending := map[string]bool{}
	for _, raw := range state.Tabs {
		var tab workModeLockTabIdentity
		if err := json.Unmarshal(raw, &tab); err != nil {
			return nil, err
		}
		if tab.ID == "" || len(tab.ID) > 120 || ids[tab.ID] {
			return nil, errors.New("invalid or duplicate session tab")
		}
		ids[tab.ID] = true
		if tab.PendingRequestID != "" {
			if normalizeWorkModeRequestID(tab.PendingRequestID) != tab.PendingRequestID || pending[tab.PendingRequestID] {
				return nil, errors.New("invalid pending request reference")
			}
			pending[tab.PendingRequestID] = true
		}
	}
	if !ids[state.ActiveTabID] {
		return nil, errors.New("invalid active conversation tab")
	}
	return pending, nil
}
func writeWorkModeLock(root string, saved *workModeLockFile) error {
	target, err := workModeLockPath(root, saved.Project)
	if err != nil {
		return err
	}
	// Do not recreate a deleted project from a late provider completion.
	if info, err := os.Stat(filepath.Dir(target)); err != nil || !info.IsDir() {
		return errors.New("project no longer exists")
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if len(data) > workModeLockMaxBytes {
		return errors.New("saved session exceeds 64 MiB; remove large attachments or unused tabs")
	}
	return atomicWriteFileUnderRoot(root, target, data, 0600)
}
func (a *App) handleWorkModeSessionLock(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Also serialize with browser claims, project switches and reply checkpoints.
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	session, ok := a.activeSessionSnapshot()
	if !ok || session.SessionID == "" || !a.requireActiveSessionMatch(w, r) {
		if !ok {
			http.Error(w, "No active browser session", http.StatusConflict)
		}
		return
	}
	project := a.activeProject()
	if project == "" || session.ActiveProject != project {
		http.Error(w, "Select an active project first", http.StatusConflict)
		return
	}
	saved, err := readWorkModeLock(a.cfg.WorkRoot, project)
	if err != nil {
		http.Error(w, "Could not load locked session: "+err.Error(), http.StatusInternalServerError)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if r.URL.Query().Get("project") != project {
			http.Error(w, "Project changed", http.StatusConflict)
			return
		}
		if saved == nil {
			writeJSON(w, 200, map[string]any{"enabled": true, "initialized": false})
			return
		}
		pending, _ := validateWorkModeLockState(saved.State)
		running := []string{}
		for id := range pending {
			if a.workModeLockedRequests[project+"\x00"+id] == saved.Generation {
				running = append(running, id)
			}
		}
		sort.Strings(running)
		if r.URL.Query().Get("receipts") == "1" {
			writeJSON(w, 200, map[string]any{"enabled": true, "generation": saved.Generation, "replies": saved.Replies, "running": running})
			return
		}
		writeJSON(w, 200, map[string]any{"enabled": true, "snapshot": saved, "running": running})
		return
	case http.MethodPost:
		var req workModeLockRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, workModeLockMaxBytes))
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "Invalid or oversized session snapshot", http.StatusBadRequest)
			return
		}
		if req.Project != project {
			http.Error(w, "Project changed", http.StatusConflict)
			return
		}
		if req.Action == "disable" {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "persistence_required", "message": "Session persistence is always enabled. Use Restart Session to start over."})
			return
		}
		pending, err := validateWorkModeLockState(req.State)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if req.Action == "enable" && saved == nil {
			generation, err := newActiveSessionID()
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			saved = &workModeLockFile{Version: 1, Project: project, Generation: generation}
		} else if req.Action != "save" || saved == nil || req.Generation != saved.Generation || req.ExpectedUpdatedAt != saved.UpdatedAt {
			writeJSON(w, 409, map[string]string{"error": "session_snapshot_conflict", "message": "The saved session changed. Sign in again to restore the latest work."})
			return
		}
		saved.State = req.State
		saved.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		for id := range saved.Replies {
			if !pending[id] {
				delete(saved.Replies, id)
			}
		}
		a.mu.RLock()
		saved.BuilderIDs = []string{}
		saved.ObserverID = a.reviewerID
		for id, on := range a.toggles {
			if on && id != saved.ObserverID {
				saved.BuilderIDs = append(saved.BuilderIDs, id)
			}
		}
		a.mu.RUnlock()
		sort.Strings(saved.BuilderIDs)
		if err := writeWorkModeLock(a.cfg.WorkRoot, saved); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, 200, map[string]any{"enabled": true, "generation": saved.Generation, "updatedAt": saved.UpdatedAt})
		return
	default:
		http.Error(w, "method not allowed", 405)
	}
}

// Project selection normally clears model toggles. Reapply just the valid
// model IDs recorded in this project's opt-in checkpoint; never run a task.
func (a *App) restoreLockedWorkModeModels(project string) error {
	saved, err := readWorkModeLock(a.cfg.WorkRoot, project)
	if err != nil || saved == nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	valid := map[string]bool{}
	for _, m := range a.cfg.Models {
		valid[modelIDString(m.ID)] = true
	}
	for _, id := range saved.BuilderIDs {
		if valid[id] && id != saved.ObserverID {
			a.toggles[id] = true
		}
	}
	if valid[saved.ObserverID] {
		a.reviewerID = saved.ObserverID
		a.toggles[saved.ObserverID] = false
	}
	return nil
}

// Only requests checkpointed before dispatch are eligible for a receipt.
// Internal Agentic calls are deliberately excluded.
func (a *App) beginLockedWorkModeReceipt(r *http.Request, id string) (project, generation string, duplicate bool) {
	if r.Method != http.MethodPost || r.Context().Value(internalAgenticCallKey{}) == true {
		return
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	session, ok := a.activeSessionSnapshot()
	if !ok || activeSessionIDFromRequest(r) != session.SessionID {
		return
	}
	project = a.activeProject()
	if project == "" || session.ActiveProject != project {
		return "", "", false
	}
	saved, err := readWorkModeLock(a.cfg.WorkRoot, project)
	if err != nil || saved == nil {
		return "", "", false
	}
	pending, _ := validateWorkModeLockState(saved.State)
	if !pending[id] {
		return "", "", false
	}
	key := project + "\x00" + id
	if a.workModeLockedRequests[key] == saved.Generation || saved.Replies[id].Status != 0 {
		return "", "", true
	}
	if a.workModeLockedRequests == nil {
		a.workModeLockedRequests = map[string]string{}
	}
	a.workModeLockedRequests[key] = saved.Generation
	return project, saved.Generation, false
}
func (a *App) finishLockedWorkModeReceipt(project, generation, id string, status int, body []byte) {
	if generation == "" {
		return
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	key := project + "\x00" + id
	if a.workModeLockedRequests[key] == generation {
		delete(a.workModeLockedRequests, key)
	}
	saved, err := readWorkModeLock(a.cfg.WorkRoot, project)
	if err != nil || saved == nil || saved.Generation != generation {
		return
	}
	pending, _ := validateWorkModeLockState(saved.State)
	if !pending[id] {
		return
	}
	if saved.Replies == nil {
		saved.Replies = map[string]workModeLockedReply{}
	}
	receipt := workModeLockedReply{Status: status}
	if status >= 200 && status < 300 && len(body) > 0 && len(body) <= workModeLockReplyMaxBytes && json.Valid(body) {
		var response workModeResponse
		if json.Unmarshal(body, &response) == nil {
			response.Diagnostics = nil
			response.Correction = nil
			response.Agentic = nil
			response.State = nil
			response.DiffFiles = nil
			if data, err := json.Marshal(response); err == nil {
				receipt.Response = data
			}
		}
	}
	saved.Replies[id] = receipt
	if err := writeWorkModeLock(a.cfg.WorkRoot, saved); err != nil {
		// A giant result may exceed the cap. Preserve the checkpoint and explicitly
		// report that the result was unavailable rather than retrying the AI call.
		saved.Replies[id] = workModeLockedReply{Status: status}
		if retryErr := writeWorkModeLock(a.cfg.WorkRoot, saved); retryErr != nil {
			a.logf("system", "warn", "Could not save locked Work Mode receipt: %v", retryErr)
		}
	}
}

// Preserve attachment and webshot folders only for opted-in projects when
// AgentGO performs its normal temporary workspace cleanup.
func cleanupWorkModeLockAware(root, tempRoot string, key func(string) string) error {
	entries, err := os.ReadDir(filepath.Join(root, "projects"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	keep := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() || !isValidProjectName(entry.Name()) {
			continue
		}
		saved, err := readWorkModeLock(root, entry.Name())
		if saved != nil || err != nil {
			keep[key(entry.Name())] = true
		}
	}
	if err := rejectSymlinkPath(root, tempRoot); err != nil {
		return err
	}
	children, err := os.ReadDir(tempRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, child := range children {
		if !keep[child.Name()] {
			if err := os.RemoveAll(filepath.Join(tempRoot, child.Name())); err != nil {
				return fmt.Errorf("clean temporary Work Mode files: %w", err)
			}
		}
	}
	return os.MkdirAll(tempRoot, 0755)
}

// Called only by an explicit, authenticated Restart Session while the reset
// mutex is held. A checkpoint in any project belongs to the current unified
// session; project files, saved memories and configuration are never removed.
func (a *App) clearPersistentWorkModeCheckpointsLocked() error {
	root := a.cfg.WorkRoot
	entries, err := os.ReadDir(filepath.Join(root, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var targets []string
	for _, entry := range entries {
		if !entry.IsDir() || !isValidProjectName(entry.Name()) {
			continue
		}
		target, err := workModeLockPath(root, entry.Name())
		if err != nil {
			return err
		}
		if err = rejectSymlinkPath(root, target); err != nil {
			return err
		}
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("invalid persistent session checkpoint")
		}
		targets = append(targets, target)
	}
	// Rename into a private staging directory before deleting. Roll back on
	// a failed move so a permission error does not leave half-cleared state.
	if len(targets) == 0 {
		return nil
	}
	stage, err := os.MkdirTemp(root, ".session-restart-")
	if err != nil {
		return err
	}
	moved := 0
	for i, target := range targets {
		if err = os.Rename(target, filepath.Join(stage, fmt.Sprint(i))); err != nil {
			for j := moved - 1; j >= 0; j-- {
				if e := os.Rename(filepath.Join(stage, fmt.Sprint(j)), targets[j]); e != nil {
					return fmt.Errorf("checkpoint restart failed: %v; recovery files retained in %s: %v", err, stage, e)
				}
			}
			_ = os.RemoveAll(stage)
			return err
		}
		moved++
	}
	if err = os.RemoveAll(stage); err != nil {
		a.logf("system", "warn", "Could not remove staged old session checkpoints: %v", err)
	}
	a.workModeLockedRequests = map[string]string{}
	return nil
}
