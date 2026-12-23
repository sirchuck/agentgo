package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	activeSessionFilename        = "activesession.json"
	activeSessionHeader          = "X-AgentGO-Session-ID"
	activeSessionReconnectHeader = "X-AgentGO-Reconnect-Attempt"
	activeSessionSchema          = 1
)

type activeSessionObserver struct {
	Enabled bool   `json:"enabled"`
	AIID    string `json:"ai_id,omitempty"`
}

type activeSessionFile struct {
	SchemaVersion int                   `json:"schema_version"`
	SessionID     string                `json:"session_id"`
	ActiveProject string                `json:"active_project"`
	ActiveAIIDs   []string              `json:"active_ai_ids"`
	Observer      activeSessionObserver `json:"observer"`
	CreatedAt     string                `json:"created_at"`
	UpdatedAt     string                `json:"updated_at"`
}

type activeSessionStatusResponse struct {
	Active      bool               `json:"active"`
	Match       bool               `json:"match"`
	Status      string             `json:"status"`
	Session     *activeSessionFile `json:"session,omitempty"`
	Fingerprint string             `json:"sessionFingerprint,omitempty"`
}

type activeSessionClaimRequest struct {
	Mode                string `json:"mode"`
	Reason              string `json:"reason,omitempty"`
	Source              string `json:"source,omitempty"`
	ClientActiveProject string `json:"clientActiveProject,omitempty"`
	Path                string `json:"path,omitempty"`
	VisibilityState     string `json:"visibilityState,omitempty"`
	NavigationType      string `json:"navigationType,omitempty"`
	WasDiscarded        bool   `json:"wasDiscarded,omitempty"`
	HasOpener           bool   `json:"hasOpener,omitempty"`
	InitialVisibility   string `json:"initialVisibility,omitempty"`
	Confirmed           bool   `json:"confirmed,omitempty"`
	ExpectedFingerprint string `json:"expectedFingerprint,omitempty"`
}

func newActiveSessionID() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (a *App) activeSessionPath() string {
	return filepath.Join(a.cfg.WorkRoot, activeSessionFilename)
}

func normalizeActiveSessionFile(session activeSessionFile) activeSessionFile {
	session.SchemaVersion = activeSessionSchema
	session.SessionID = strings.TrimSpace(session.SessionID)
	session.ActiveProject = strings.TrimSpace(session.ActiveProject)
	session.Observer.AIID = strings.TrimSpace(session.Observer.AIID)
	seen := map[string]bool{}
	ids := make([]string, 0, len(session.ActiveAIIDs))
	for _, id := range session.ActiveAIIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || id == session.Observer.AIID {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Strings(ids)
	session.ActiveAIIDs = ids
	if !session.Observer.Enabled {
		session.Observer.AIID = ""
	}
	return session
}

func (a *App) activeSessionSnapshot() (activeSessionFile, bool) {
	a.activeSessionMu.Lock()
	defer a.activeSessionMu.Unlock()
	if strings.TrimSpace(a.activeSession.SessionID) == "" {
		return activeSessionFile{}, false
	}
	copySession := a.activeSession
	copySession.ActiveAIIDs = append([]string(nil), a.activeSession.ActiveAIIDs...)
	return copySession, true
}

func (a *App) tryActiveSessionSnapshot() (activeSessionFile, bool, bool) {
	if !a.activeSessionMu.TryLock() {
		return activeSessionFile{}, false, false
	}
	defer a.activeSessionMu.Unlock()
	if strings.TrimSpace(a.activeSession.SessionID) == "" {
		return activeSessionFile{}, false, true
	}
	copySession := a.activeSession
	copySession.ActiveAIIDs = append([]string(nil), a.activeSession.ActiveAIIDs...)
	return copySession, true, true
}

func (a *App) persistActiveSession(session activeSessionFile) error {
	return a.persistActiveSessionVersion(session, false)
}

func (a *App) persistActiveSessionVersion(session activeSessionFile, onlyIfCurrent bool) error {
	session = normalizeActiveSessionFile(session)
	if session.SessionID == "" {
		return errors.New("active session requires a session ID")
	}
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	// Keep the on-disk record and in-memory snapshot ordered as one operation.
	// This mutex is dedicated to active-session persistence and never aliases the
	// broader application-state mutex.
	a.activeSessionMu.Lock()
	defer a.activeSessionMu.Unlock()
	if onlyIfCurrent && (a.activeSession.SessionID != session.SessionID || a.activeSession.ActiveProject != session.ActiveProject) {
		return nil
	}
	if err := atomicWriteFile(a.activeSessionPath(), data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(a.activeSessionPath(), 0o600); err != nil {
		return err
	}
	a.activeSession = session
	return nil
}

func (a *App) clearActiveSession() error {
	a.activeSessionMu.Lock()
	defer a.activeSessionMu.Unlock()
	if err := os.Remove(a.activeSessionPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	a.activeSession = activeSessionFile{}
	return nil
}

func (a *App) rotateActiveSession(projectName string) (activeSessionFile, error) {
	id, err := newActiveSessionID()
	if err != nil {
		return activeSessionFile{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	session := activeSessionFile{
		SchemaVersion: activeSessionSchema,
		SessionID:     id,
		ActiveProject: strings.TrimSpace(projectName),
		ActiveAIIDs:   []string{},
		Observer:      activeSessionObserver{},
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := a.persistActiveSession(session); err != nil {
		return activeSessionFile{}, err
	}
	a.resetComputerManagementSession()
	a.resetActiveSessionMismatchDiagnostics()
	return session, nil
}

// Project selection changes the persistent workspace, not browser ownership.
// Call with sessionResetMu held. Rotate only when there is no existing lease.
func (a *App) setBrowserSessionProjectLocked(project string) (activeSessionFile, error) {
	session, ok := a.activeSessionSnapshot()
	if !ok {
		return a.rotateActiveSession(project)
	}
	projectChanged := session.ActiveProject != strings.TrimSpace(project)
	session.ActiveProject = strings.TrimSpace(project)
	session.ActiveAIIDs = []string{}
	session.Observer = activeSessionObserver{}
	session.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := a.persistActiveSession(session); err != nil {
		return activeSessionFile{}, err
	}
	if projectChanged {
		a.resetComputerManagementSession()
	}
	return session, nil
}

func (a *App) syncActiveSessionFromRuntime() error {
	session, ok := a.activeSessionSnapshot()
	if !ok {
		return nil
	}
	a.mu.RLock()
	projectName := strings.TrimSpace(a.activeProjectName)
	builderIDs := []string{}
	for id, enabled := range a.toggles {
		if enabled && id != a.reviewerID {
			builderIDs = append(builderIDs, id)
		}
	}
	observerID := strings.TrimSpace(a.reviewerID)
	a.mu.RUnlock()
	if projectName == "" || projectName != session.ActiveProject {
		return nil
	}
	sort.Strings(builderIDs)
	session.ActiveAIIDs = builderIDs
	session.Observer = activeSessionObserver{Enabled: observerID != "", AIID: observerID}
	session.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return a.persistActiveSessionVersion(session, true)
}

func (a *App) restoreActiveSession() error {
	data, err := os.ReadFile(a.activeSessionPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var session activeSessionFile
	if err := json.Unmarshal(data, &session); err != nil {
		return err
	}
	session = normalizeActiveSessionFile(session)
	if session.SessionID == "" || (session.ActiveProject != "" && !isValidProjectName(session.ActiveProject)) {
		return a.clearActiveSession()
	}
	if session.ActiveProject == "" {
		session.ActiveAIIDs = []string{}
		session.Observer = activeSessionObserver{}
		session.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		return a.persistActiveSession(session)
	}
	projects, err := a.listProjects()
	if err != nil {
		return err
	}
	projectFound := false
	for _, project := range projects {
		if project.Name == session.ActiveProject {
			projectFound = true
			break
		}
	}
	if !projectFound {
		return a.clearActiveSession()
	}
	validModels := map[string]bool{}
	for _, model := range a.cfg.Models {
		validModels[modelIDString(model.ID)] = true
	}
	a.mu.Lock()
	a.activeProjectName = session.ActiveProject
	for id := range a.toggles {
		a.toggles[id] = false
	}
	restoredBuilderIDs := make([]string, 0, len(session.ActiveAIIDs))
	for _, id := range session.ActiveAIIDs {
		if validModels[id] {
			a.toggles[id] = true
			restoredBuilderIDs = append(restoredBuilderIDs, id)
		}
	}
	session.ActiveAIIDs = restoredBuilderIDs
	a.reviewerID = ""
	if session.Observer.Enabled && validModels[session.Observer.AIID] {
		a.reviewerID = session.Observer.AIID
		a.toggles[session.Observer.AIID] = false
	} else {
		session.Observer = activeSessionObserver{}
	}
	a.mu.Unlock()
	session.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return a.persistActiveSession(session)
}

func activeSessionIDFromRequest(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get(activeSessionHeader))
}

func activeSessionFingerprint(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "empty"
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:6])
}

func activeSessionRequestRoute(r *http.Request) string {
	if r == nil || r.URL == nil {
		return "unknown"
	}
	route := strings.TrimSpace(r.URL.Path)
	if route == "" {
		return "unknown"
	}
	return route
}

func (a *App) resetActiveSessionMismatchDiagnostics() {
	a.sessionMismatchLogMu.Lock()
	a.sessionMismatchLogKey = ""
	a.sessionMismatchSuppressed = 0
	a.sessionMismatchLogMu.Unlock()
}

func (a *App) logActiveSessionMismatch(r *http.Request, incomingSessionID, activeSessionID string) {
	incomingFingerprint := activeSessionFingerprint(incomingSessionID)
	activeFingerprint := activeSessionFingerprint(activeSessionID)
	key := incomingFingerprint + ":" + activeFingerprint

	a.sessionMismatchLogMu.Lock()
	if a.sessionMismatchLogKey == key {
		a.sessionMismatchSuppressed++
		a.sessionMismatchLogMu.Unlock()
		return
	}
	a.sessionMismatchLogKey = key
	a.sessionMismatchSuppressed = 0
	a.sessionMismatchLogMu.Unlock()

	remote := "unknown"
	if r != nil && strings.TrimSpace(r.RemoteAddr) != "" {
		remote = strings.TrimSpace(r.RemoteAddr)
	}
	log.Printf("[WARN] AgentGO received stale session ID at %s route=%s incoming=%s active=%s remote=%s; repeated warnings for this session pair are suppressed", time.Now().Format("15:04:05"), activeSessionRequestRoute(r), incomingFingerprint, activeFingerprint, remote)
}

func (a *App) noteActiveSessionMatchedRequest(r *http.Request, activeSessionID string) {
	reconnectAttempt := r != nil && strings.TrimSpace(r.Header.Get(activeSessionReconnectHeader)) != ""
	if !reconnectAttempt {
		return
	}
	a.sessionMismatchLogMu.Lock()
	suppressed := a.sessionMismatchSuppressed
	a.sessionMismatchLogKey = ""
	a.sessionMismatchSuppressed = 0
	a.sessionMismatchLogMu.Unlock()
	remote := "unknown"
	if r != nil && strings.TrimSpace(r.RemoteAddr) != "" {
		remote = strings.TrimSpace(r.RemoteAddr)
	}
	log.Printf("[INFO] AgentGO session reconnected at %s route=%s session=%s remote=%s suppressed_mismatch_attempts=%d", time.Now().Format("15:04:05"), activeSessionRequestRoute(r), activeSessionFingerprint(activeSessionID), remote, suppressed)
}

func (a *App) activeSessionMatchesRequest(r *http.Request) bool {
	session, ok := a.activeSessionSnapshot()
	if !ok {
		return true
	}
	return activeSessionIDFromRequest(r) == session.SessionID
}

func (a *App) requireActiveSessionMatch(w http.ResponseWriter, r *http.Request) bool {
	session, ok := a.activeSessionSnapshot()
	if !ok {
		return true
	}
	incomingSessionID := activeSessionIDFromRequest(r)
	if incomingSessionID == session.SessionID {
		a.noteActiveSessionMatchedRequest(r, session.SessionID)
		return true
	}
	if incomingSessionID == "" {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "session_unattached",
			"message": "This page is not attached to the active session. Sign in to reclaim it.",
		})
		return false
	}
	a.logActiveSessionMismatch(r, incomingSessionID, session.SessionID)
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":   "session_mismatch",
		"message": "Another device is active. Sign in to reclaim the saved session.",
	})
	return false
}

// Login is the only automatic ownership transfer. Keep the same project,
// model selection and saved Work Mode generations across device changes.
// Caller holds sessionResetMu.
func (a *App) transferPersistentBrowserSessionLocked() (activeSessionFile, error) {
	project := a.activeProject()
	if taskProject := a.persistentAgenticProject(); taskProject != "" && taskProject != project {
		if err := a.setActiveProject(taskProject); err != nil {
			return activeSessionFile{}, err
		}
		project = taskProject
	}
	session, exists := a.activeSessionSnapshot()
	if !exists {
		session.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	id, err := newActiveSessionID()
	if err != nil {
		return activeSessionFile{}, err
	}
	session.SessionID = id
	session.ActiveProject = project
	session.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	a.mu.RLock()
	session.ActiveAIIDs = []string{}
	session.Observer = activeSessionObserver{Enabled: a.reviewerID != "", AIID: a.reviewerID}
	for id, on := range a.toggles {
		if on && id != a.reviewerID {
			session.ActiveAIIDs = append(session.ActiveAIIDs, id)
		}
	}
	a.mu.RUnlock()
	if err = a.persistActiveSession(session); err != nil {
		return activeSessionFile{}, err
	}
	a.resetComputerManagementSession()
	a.resetActiveSessionMismatchDiagnostics()
	a.logf("system", "info", "Authenticated browser acquired persistent session; lease=%s project=%q", activeSessionFingerprint(id), project)
	return session, nil
}

// Reloads and hidden pages never reset or take ownership. A new or displaced
// browser must authenticate through the login screen, not a confirmation popup.
func (a *App) handleActiveSessionClaim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req activeSessionClaimRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "resume" && mode != "fresh" && mode != "takeover" {
		http.Error(w, "invalid claim mode", 400)
		return
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	current, exists := a.activeSessionSnapshot()
	incoming := activeSessionIDFromRequest(r)
	fingerprint := activeSessionFingerprint(current.SessionID)
	a.logf("system", "info", "Browser session claim: mode=%q navigation=%q wasDiscarded=%t initialVisibility=%q visibility=%q incoming=%s active=%s project=%q", mode, req.NavigationType, req.WasDiscarded, req.InitialVisibility, req.VisibilityState, activeSessionFingerprint(incoming), fingerprint, a.activeProject())
	if !strings.EqualFold(strings.TrimSpace(req.VisibilityState), "visible") {
		writeJSON(w, 409, map[string]any{"error": "session_deferred", "message": "Session attachment deferred until this tab is visible."})
		return
	}
	if !exists || incoming != current.SessionID || (a.passwordProtectionEnabled() && !a.hasValidWebSession(r)) {
		writeJSON(w, 409, map[string]any{"error": "session_reauthentication_required", "message": "Sign in to restore the saved AgentGO session."})
		return
	}
	projects, err := a.listProjects()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	a.noteActiveSessionMatchedRequest(r, current.SessionID)
	writeJSON(w, 200, projectListResponse{ActiveProject: a.activeProject(), Projects: projects, SessionID: current.SessionID})
}

func (a *App) handleActiveSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	session, ok := a.activeSessionSnapshot()
	if !ok {
		writeJSON(w, http.StatusOK, activeSessionStatusResponse{Active: false, Match: activeSessionIDFromRequest(r) == "", Status: "none", Fingerprint: "empty"})
		return
	}
	incomingSessionID := activeSessionIDFromRequest(r)
	match := incomingSessionID == session.SessionID
	status := "mismatch"
	if match {
		status = "matched"
		a.noteActiveSessionMatchedRequest(r, session.SessionID)
	} else if incomingSessionID == "" {
		status = "unattached"
	} else {
		a.logActiveSessionMismatch(r, incomingSessionID, session.SessionID)
	}
	fingerprint := activeSessionFingerprint(session.SessionID)
	// A stale or unattached browser may learn that a session exists and which
	// project owns it, but it must not receive the key needed to impersonate it.
	if !match {
		session.SessionID = ""
	}
	writeJSON(w, http.StatusOK, activeSessionStatusResponse{Active: true, Match: match, Status: status, Session: &session, Fingerprint: fingerprint})
}
