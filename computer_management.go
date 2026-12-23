package main

// Mode and approval storage are separate from direct host file operations.
// Host execution reuses these exact per-project grants and rechecks them at dispatch.
import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	computerManagementStoreVersion   = 1
	computerManagementMaxGrants      = 128
	computerManagementReviewLifetime = 10 * time.Minute
)

type computerManagementGrant struct {
	ID            string                    `json:"id"`
	Command       computerManagementCommand `json:"command"`
	Scope         string                    `json:"scope"`
	CreatedAt     string                    `json:"createdAt"`
	ExpiresAt     string                    `json:"expiresAt,omitempty"`
	Sensitive     bool                      `json:"sensitive"`
	Reason        string                    `json:"reason,omitempty"`
	HostOperation *cmmHostOperation         `json:"hostOperation,omitempty"`
}

type computerManagementReview struct {
	ID            string                    `json:"id"`
	Command       computerManagementCommand `json:"command"`
	Sensitive     bool                      `json:"sensitive"`
	Reason        string                    `json:"reason,omitempty"`
	AllowedScopes []string                  `json:"allowedScopes"`
	CreatedAt     string                    `json:"createdAt"`
	ExpiresAt     string                    `json:"expiresAt"`
	Operation     *cmmHostOperation         `json:"operation,omitempty"`
}

type computerManagementState struct {
	Project           string
	Lease             string
	Generation        string
	Enabled           bool
	Acknowledged      bool
	Grants            []computerManagementGrant // Once and Session only; never persisted.
	Pending           []computerManagementReview
	Folders           []cmmFolderGrant
	PendingFolders    []cmmFolderReview
	PendingFiles      []cmmFileReview
	ApprovedFileReads []cmmApprovedFileRead
	FileOutcomes      []cmmFileResult
	NetworkGrants     []cmmNetworkGrant
	PendingNetwork    []cmmNetworkReview
}

type computerManagementResponse struct {
	OK                   bool                       `json:"ok"`
	Project              string                     `json:"project"`
	Generation           string                     `json:"generation"`
	Enabled              bool                       `json:"enabled"`
	Acknowledged         bool                       `json:"acknowledged"`
	Busy                 bool                       `json:"busy"`
	HostActionsAvailable bool                       `json:"hostActionsAvailable"`
	LibraryError         string                     `json:"libraryError,omitempty"`
	Commands             []computerManagementGrant  `json:"commands"`
	Pending              []computerManagementReview `json:"pending"`
	FileActionsAvailable bool                       `json:"fileActionsAvailable"`
	Folders              []cmmFolderGrant           `json:"folders"`
	PendingFolders       []cmmFolderReview          `json:"pendingFolders"`
	PendingFiles         []cmmFileReview            `json:"pendingFiles"`
	Network              []cmmNetworkGrant          `json:"network"`
	PendingNetwork       []cmmNetworkReview         `json:"pendingNetwork"`
}

type computerManagementRequest struct {
	Project     string                    `json:"project"`
	Generation  string                    `json:"generation"`
	Action      string                    `json:"action"`
	Acknowledge bool                      `json:"acknowledge,omitempty"`
	Command     computerManagementCommand `json:"command,omitempty"`
	RequestID   string                    `json:"requestId,omitempty"`
	Scope       string                    `json:"scope,omitempty"`
	GrantID     string                    `json:"grantId,omitempty"`
}

type computerManagementStore struct {
	Version  int                       `json:"version"`
	Project  string                    `json:"project"`
	Commands []computerManagementGrant `json:"commands"`
}

// Caller holds sessionResetMu, so no admitted task can race a mode change.
// ignoreCurrentWrite is 1 only for the current mutating browser request.
func (a *App) computerManagementBusyLocked(ignoreCurrentWrite int) bool {
	if a.browserSessionOps > ignoreCurrentWrite || len(a.workModeLockedRequests) > 0 || a.persistentAgenticProject() != "" {
		return true
	}
	a.mu.RLock()
	busy := len(a.activeCancels) > 0 || len(a.activeOutfitRunsByProject) > 0
	a.mu.RUnlock()
	if busy || len(a.modelActivitySnapshot()) > 0 {
		return true
	}
	a.phase7DesktopMu.Lock()
	busy = a.phase7DesktopRunning
	a.phase7DesktopMu.Unlock()
	return busy
}

// This generation is independent of the browser lease. Reset Work Session can
// keep that lease, but must still invalidate every outstanding consent dialog.
// Caller holds sessionResetMu when used in a session/project lifecycle change.
func (a *App) resetComputerManagementSession() {
	a.computerManagementMu.Lock()
	a.computerManagementState = computerManagementState{}
	a.computerManagementMu.Unlock()
}

func (a *App) computerManagementEnabled(project string) bool {
	session, exists := a.activeSessionSnapshot()
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	s := a.computerManagementState
	return exists && project != "" && s.Project == project && s.Lease == session.SessionID && s.Enabled && s.Acknowledged
}

// Called with computerManagementMu and sessionResetMu held.
func (a *App) computerManagementContextLocked(project, lease string) error {
	s := &a.computerManagementState
	if s.Project == project && s.Lease == lease && s.Generation != "" {
		return nil
	}
	generation, err := newActiveSessionID()
	if err != nil {
		return err
	}
	a.computerManagementState = computerManagementState{Project: project, Lease: lease, Generation: generation, Grants: []computerManagementGrant{}, Pending: []computerManagementReview{}}
	return nil
}

func (a *App) computerManagementStorePath(project string) (string, error) {
	root, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(root, "computer-management-commands.json")
}

func (a *App) loadComputerManagementGrants(project string) ([]computerManagementGrant, error) {
	path, err := a.computerManagementStorePath(project)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return []computerManagementGrant{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var saved computerManagementStore
	decoder := json.NewDecoder(io.LimitReader(f, (4<<20)+1))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&saved); err != nil {
		return nil, errors.New("the saved command library is invalid; no permissions were loaded")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || saved.Version != computerManagementStoreVersion || saved.Project != project || len(saved.Commands) > computerManagementMaxGrants {
		return nil, errors.New("the saved command library does not match this project")
	}
	ids := map[string]bool{}
	for _, grant := range saved.Commands {
		if grant.Scope != "always" || grant.HostOperation != nil || grant.ID == "" || ids[grant.ID] || grant.Sensitive || computerManagementSensitiveReason(grant.Command) != "" || len(grant.Command.ExecutableSHA256) != 64 {
			return nil, errors.New("the saved command library contains an invalid reusable permission")
		}
		ids[grant.ID] = true
	}
	if saved.Commands == nil {
		saved.Commands = []computerManagementGrant{}
	}
	return saved.Commands, nil
}

func (a *App) saveComputerManagementGrants(project string, grants []computerManagementGrant) error {
	if len(grants) > computerManagementMaxGrants {
		return errors.New("the project command library is full; revoke unused permissions first")
	}
	path, err := a.computerManagementStorePath(project)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(computerManagementStore{Version: computerManagementStoreVersion, Project: project, Commands: grants}, "", "  ")
	if err != nil {
		return err
	}
	if len(b) > 4<<20 {
		return errors.New("the project command library exceeds its size limit")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, append(b, '\n'), 0600)
}

func computerManagementExpired(expires string, now time.Time) bool {
	if expires == "" {
		return false
	}
	value, err := time.Parse(time.RFC3339Nano, expires)
	return err != nil || !now.Before(value)
}

func (a *App) computerManagementPruneLocked() {
	s := &a.computerManagementState
	now := time.Now()
	pending := []computerManagementReview{}
	for _, item := range s.Pending {
		if !computerManagementExpired(item.ExpiresAt, now) {
			pending = append(pending, item)
		}
	}
	s.Pending = pending
	grants := []computerManagementGrant{}
	for _, grant := range s.Grants {
		if !computerManagementExpired(grant.ExpiresAt, now) {
			grants = append(grants, grant)
		}
	}
	s.Grants = grants
	folders := []cmmFolderGrant{}
	for _, g := range s.Folders {
		if !computerManagementExpired(g.ExpiresAt, now) {
			folders = append(folders, g)
		}
	}
	s.Folders = folders
	reviews := []cmmFolderReview{}
	for _, r := range s.PendingFolders {
		if !computerManagementExpired(r.ExpiresAt, now) {
			reviews = append(reviews, r)
		}
	}
	s.PendingFolders = reviews
	files := []cmmFileReview{}
	for _, r := range s.PendingFiles {
		if !computerManagementExpired(r.ExpiresAt, now) {
			files = append(files, r)
		}
	}
	s.PendingFiles = files
	a.cmmPruneNetworkLocked(now)
}

func (a *App) computerManagementFailClosedLocked() {
	a.computerManagementState.Enabled = false
	a.computerManagementState.Grants = []computerManagementGrant{}
	a.computerManagementState.Pending = []computerManagementReview{}
	a.computerManagementState.Folders = []cmmFolderGrant{}
	a.computerManagementState.PendingFolders = []cmmFolderReview{}
	a.computerManagementState.PendingFiles = []cmmFileReview{}
	a.computerManagementState.ApprovedFileReads = nil
	a.cmmDisableNetworkLocked(true)
}

func (a *App) computerManagementResponseLocked(busy bool) (computerManagementResponse, error) {
	a.computerManagementPruneLocked()
	s := &a.computerManagementState
	grants, err := a.loadComputerManagementGrants(s.Project)
	folders, folderErr := a.cmmFolderGrantsLocked()
	if err == nil {
		err = folderErr
	}
	network, networkErr := a.cmmNetworkGrantsLocked()
	if err == nil {
		err = networkErr
	}
	if err != nil {
		// A corrupt or inaccessible permission store is never permission to
		// continue. Keep status readable so the user can see that access is off.
		a.computerManagementFailClosedLocked()
		return computerManagementResponse{OK: true, Project: s.Project, Generation: s.Generation, Acknowledged: s.Acknowledged, Busy: busy, LibraryError: "The saved permission library could not be read. Computer Management Mode is off; no host actions are authorized.", Commands: []computerManagementGrant{}, Pending: []computerManagementReview{}}, nil
	}
	grants = append(grants, s.Grants...)
	sort.Slice(grants, func(i, j int) bool { return grants[i].CreatedAt > grants[j].CreatedAt })
	return computerManagementResponse{OK: true, Project: s.Project, Generation: s.Generation, Enabled: s.Enabled, Acknowledged: s.Acknowledged, Busy: busy, HostActionsAvailable: cmmHostProcessesAvailable(), FileActionsAvailable: cmmDirectFilesSupported(), Commands: grants, Pending: s.Pending, Folders: folders, PendingFolders: s.PendingFolders, PendingFiles: s.PendingFiles, Network: network, PendingNetwork: s.PendingNetwork}, nil
}

// The outer web middleware enforces authentication and same-origin mutations.
// CMM also requires a real attached browser lease even on password-free hosts;
// internal model calls can never consent on a user's behalf.
func (a *App) computerManagementRequestContext(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	if r.Context().Value(internalAgenticCallKey{}) == true {
		http.Error(w, "Only the user can change Computer Management permissions", http.StatusForbidden)
		return "", "", false
	}
	// The password-free startup acknowledgment also issues this cookie. A
	// local program holding only the persisted browser lease cannot consent.
	if !a.hasValidWebSession(r) {
		http.Error(w, "Sign in to AgentGO before reviewing computer permissions", http.StatusUnauthorized)
		return "", "", false
	}
	session, exists := a.activeSessionSnapshot()
	if !exists || session.SessionID == "" {
		http.Error(w, "Sign in to the active AgentGO session first", http.StatusConflict)
		return "", "", false
	}
	if !a.requireActiveSessionMatch(w, r) {
		return "", "", false
	}
	project := a.activeProject()
	if project == "" || session.ActiveProject != project {
		http.Error(w, "Select an active project first", http.StatusConflict)
		return "", "", false
	}
	return project, session.SessionID, true
}

func decodeComputerManagementRequest(w http.ResponseWriter, r *http.Request, req *computerManagementRequest) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		http.Error(w, "Computer Management changes require a JSON request", http.StatusUnsupportedMediaType)
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(req); err != nil {
		http.Error(w, "Invalid or oversized Computer Management request", http.StatusBadRequest)
		return false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "Send one Computer Management request at a time", http.StatusBadRequest)
		return false
	}
	return true
}

func (a *App) handleComputerManagement(w http.ResponseWriter, r *http.Request) {
	a.handleComputerManagementRequest(w, r, false)
}

func (a *App) handleComputerManagementCommands(w http.ResponseWriter, r *http.Request) {
	a.handleComputerManagementRequest(w, r, true)
}

func (a *App) handleComputerManagementRequest(w http.ResponseWriter, r *http.Request, commands bool) {
	var auditProject string
	var auditEvent *cmmFileAuditEvent
	// Registration before lock defers guarantees disk logging runs after all
	// consent/session mutexes have been released.
	defer func() {
		if auditEvent != nil {
			if err := a.cmmRecordFileAudit(auditProject, *auditEvent); err != nil {
				a.logf("system", "warn", "Computer Management permission activity could not be recorded for project %q", auditProject)
			}
		}
	}()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	project, lease, ok := a.computerManagementRequestContext(w, r)
	if !ok {
		return
	}
	var req computerManagementRequest
	if r.Method == http.MethodGet {
		if r.URL.Query().Get("project") != project {
			http.Error(w, "The active project changed; reopen Computer Management", http.StatusConflict)
			return
		}
	} else if !decodeComputerManagementRequest(w, r, &req) {
		return
	}
	ignoreWrite := 0
	if r.Method == http.MethodPost {
		ignoreWrite = 1
	}
	busy := a.computerManagementBusyLocked(ignoreWrite)
	if commands {
		busy = a.cmmFileWorkBusyLocked(ignoreWrite)
	}
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err := a.computerManagementContextLocked(project, lease); err != nil {
		http.Error(w, "Could not initialize Computer Management consent", http.StatusInternalServerError)
		return
	}
	a.computerManagementPruneLocked()
	s := &a.computerManagementState
	if r.Method == http.MethodGet {
		state, err := a.computerManagementResponseLocked(busy)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, 200, state)
		return
	}
	if req.Project != project || req.Generation == "" || req.Generation != s.Generation {
		http.Error(w, "The Work Session or project changed; reopen Computer Management", http.StatusConflict)
		return
	}
	if !commands {
		if req.Action != "enable" && req.Action != "disable" {
			http.Error(w, "Unknown Computer Management mode action", 400)
			return
		}
		if busy {
			http.Error(w, "Finish or stop active work before changing Computer Management Mode", 409)
			return
		}
		auditProject = project
		auditEvent = &cmmFileAuditEvent{Action: "mode_" + req.Action, Result: "denied", Source: "user"}
		// Consent must not become active when its stored policy cannot be read.
		// Fail closed before touching state so an HTTP error is never a hidden
		// successful enable. Disabling is permitted even if the store is broken.
		if req.Action == "enable" {
			_, err := a.loadComputerManagementGrants(project)
			if err == nil {
				_, err = a.cmmLoadFolderGrants(project)
			}
			if err == nil {
				_, err = a.cmmLoadNetworkGrants(project)
			}
			if err == nil {
				_, err = a.cmmLoadActivitySettings(project)
			}
			if err != nil {
				a.computerManagementFailClosedLocked()
				http.Error(w, err.Error(), 500)
				return
			}
		}
		if req.Action == "enable" {
			if !s.Acknowledged && !req.Acknowledge {
				http.Error(w, "Acknowledge Computer Management access for this Work Session first", 409)
				return
			}
			s.Enabled, s.Acknowledged = true, true
		} else {
			s.Enabled = false
			s.Pending = []computerManagementReview{}
			kept := []computerManagementGrant{}
			for _, grant := range s.Grants {
				if grant.Scope == "session" {
					kept = append(kept, grant)
				}
			}
			s.Grants = kept
			s.PendingFolders = []cmmFolderReview{}
			s.PendingFiles = []cmmFileReview{}
			s.ApprovedFileReads = nil
			keptFolders := []cmmFolderGrant{}
			for _, g := range s.Folders {
				if g.Scope == "session" {
					keptFolders = append(keptFolders, g)
				}
			}
			s.Folders = keptFolders
			a.cmmDisableNetworkLocked(false)
		}
		a.logf("system", "info", "Computer Management Mode %s for project %q; no host command was executed", req.Action, project)
		auditEvent.Result = "completed"
		state, err := a.computerManagementResponseLocked(false)
		if err != nil {
			if req.Action == "disable" {
				writeJSON(w, 200, computerManagementResponse{OK: true, Project: s.Project, Generation: s.Generation, Acknowledged: s.Acknowledged, Commands: []computerManagementGrant{}, Pending: []computerManagementReview{}})
				return
			}
			s.Enabled = false
			http.Error(w, err.Error(), 500)
			return
		}
		writeJSON(w, 200, state)
		return
	}
	auditProject = project
	auditEvent = &cmmFileAuditEvent{Action: "command_permission_" + req.Action, Result: "denied", Source: "user"}
	if req.Action == "request" {
		auditEvent.Command = &req.Command
	}
	if req.Action == "approve" {
		for _, pending := range s.Pending {
			if pending.ID == req.RequestID {
				copy := pending.Command
				auditEvent.Command = &copy
				break
			}
		}
	}
	var review *computerManagementReview
	var err error
	if req.Action == "request" || req.Action == "approve" {
		if _, err := a.loadComputerManagementGrants(project); err != nil {
			a.computerManagementFailClosedLocked()
			http.Error(w, err.Error(), 500)
			return
		}
	}
	switch req.Action {
	case "request":
		if !s.Enabled || !s.Acknowledged {
			http.Error(w, "Enable Computer Management Mode first", 409)
			return
		}
		if busy {
			http.Error(w, "Wait for active work before preparing a new command permission", 409)
			return
		}
		review, err = a.computerManagementCreateReviewLocked(req.Command)
	case "approve":
		if !s.Enabled || !s.Acknowledged {
			http.Error(w, "Computer Management Mode is off; no permission was granted", 409)
			return
		}
		if busy {
			http.Error(w, "Wait for active work before changing command permissions", 409)
			return
		}
		err = a.computerManagementApproveLocked(req.RequestID, req.Scope)
	case "revoke":
		err = a.computerManagementRevokeLocked(req.GrantID)
	case "dismiss":
		found := false
		for i, pending := range s.Pending {
			if pending.ID == req.RequestID {
				s.Pending = append(s.Pending[:i], s.Pending[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			err = errors.New("this command review has already expired or been closed")
		}
	default:
		http.Error(w, "Unknown command permission action", 400)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	auditEvent.Result = "completed"
	if req.Action == "approve" {
		auditEvent.Result = "approved_" + req.Scope
	}
	state, err := a.computerManagementResponseLocked(busy)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	response := map[string]any{"ok": true, "state": state}
	if review != nil {
		response["request"] = review
	}
	writeJSON(w, 200, response)
}

func (a *App) computerManagementCreateReviewLocked(command computerManagementCommand) (*computerManagementReview, error) {
	if len(a.computerManagementState.Pending) >= 16 {
		return nil, errors.New("close an existing command review before adding another")
	}
	normalized, err := a.normalizeComputerManagementCommand(command)
	if err != nil {
		return nil, err
	}
	id, err := newActiveSessionID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	reason := computerManagementSensitiveReason(normalized)
	scopes := []string{"once", "session", "always"}
	if reason != "" {
		scopes = []string{"once"}
	}
	review := computerManagementReview{ID: id, Command: normalized, Sensitive: reason != "", Reason: reason, AllowedScopes: scopes, CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano)}
	a.computerManagementState.Pending = append(a.computerManagementState.Pending, review)
	return &review, nil
}

func (a *App) computerManagementApproveLocked(requestID, scope string) error {
	s := &a.computerManagementState
	index := -1
	for i, request := range s.Pending {
		if request.ID == requestID {
			index = i
			break
		}
	}
	if index < 0 {
		return errors.New("this command review expired or was already answered")
	}
	review := s.Pending[index]
	if computerManagementExpired(review.ExpiresAt, time.Now()) {
		return errors.New("this command review expired; review the command again")
	}
	if scope != "once" && scope != "session" && scope != "always" {
		return errors.New("choose Once, Session or Always")
	}
	normalized, err := a.normalizeComputerManagementCommand(review.Command)
	if err != nil {
		return err
	}
	if computerManagementCommandKey(normalized) != computerManagementCommandKey(review.Command) {
		return errors.New("the executable or access scope changed after review; review a new request")
	}
	reason := computerManagementSensitiveReason(normalized)
	if (reason != "" || review.Operation != nil && (review.Operation.RequireReview || review.Operation.Force)) && scope != "once" {
		return errors.New("this sensitive command requires fresh Allow Once consent every time")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	grant := computerManagementGrant{ID: id, Command: normalized, Scope: scope, CreatedAt: now.Format(time.RFC3339Nano), Sensitive: reason != "", Reason: reason}
	if scope == "once" {
		grant.HostOperation = review.Operation
		grant.ExpiresAt = now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano)
	}
	if scope == "always" {
		grants, err := a.loadComputerManagementGrants(s.Project)
		if err != nil {
			return err
		}
		// Reapproval replaces the same exact grant instead of creating duplicates.
		filtered := []computerManagementGrant{}
		for _, old := range grants {
			if computerManagementCommandKey(old.Command) != computerManagementCommandKey(grant.Command) {
				filtered = append(filtered, old)
			}
		}
		if err := a.saveComputerManagementGrants(s.Project, append(filtered, grant)); err != nil {
			return err
		}
	} else {
		if len(s.Grants) >= computerManagementMaxGrants {
			return errors.New("too many temporary command permissions; revoke unused entries")
		}
		s.Grants = append(s.Grants, grant)
	}
	s.Pending = append(s.Pending[:index], s.Pending[index+1:]...)
	a.logf("system", "info", "Computer Management command permission approved for project %q with scope %s; command details omitted", s.Project, scope)
	return nil
}

func (a *App) computerManagementRevokeLocked(grantID string) error {
	if grantID == "" {
		return errors.New("select a command permission to revoke")
	}
	s := &a.computerManagementState
	for i, grant := range s.Grants {
		if grant.ID == grantID {
			s.Grants = append(s.Grants[:i], s.Grants[i+1:]...)
			a.logf("system", "info", "Temporary Computer Management permission revoked for project %q", s.Project)
			return nil
		}
	}
	grants, err := a.loadComputerManagementGrants(s.Project)
	if err != nil {
		return err
	}
	for i, grant := range grants {
		if grant.ID == grantID {
			if err := a.saveComputerManagementGrants(s.Project, append(grants[:i], grants[i+1:]...)); err != nil {
				return err
			}
			a.logf("system", "info", "Saved Computer Management permission revoked for project %q", s.Project)
			return nil
		}
	}
	return errors.New("this command permission was already revoked or belongs to another project")
}

// Authorization seam for the host executor. It performs no command
// dispatch. The executor must hold sessionResetMu from its final authorization
// through registering the operation; preflight checks must use consume=false.
// Once consumption and revocation serialize on computerManagementMu.
func (a *App) authorizeComputerManagementCommandLocked(project, lease, generation string, command computerManagementCommand, consume bool) (computerManagementGrant, error) {
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	a.computerManagementPruneLocked()
	s := &a.computerManagementState
	current, exists := a.activeSessionSnapshot()
	if !exists || current.SessionID != lease || current.ActiveProject != project || a.activeProject() != project || s.Project != project || s.Lease != lease || s.Generation != generation || !s.Enabled || !s.Acknowledged {
		return computerManagementGrant{}, errors.New("Computer Management consent is not active for this project and Work Session")
	}
	normalized, err := a.normalizeComputerManagementCommand(command)
	if err != nil {
		return computerManagementGrant{}, err
	}
	key := computerManagementCommandKey(normalized)
	reason := computerManagementSensitiveReason(normalized)
	grants, err := a.loadComputerManagementGrants(project)
	if err != nil {
		a.computerManagementFailClosedLocked()
		return computerManagementGrant{}, err
	}
	// A current Once approval is preferred and atomically consumed at dispatch.
	for _, scope := range []string{"once", "session"} {
		for i, grant := range s.Grants {
			if grant.HostOperation == nil && grant.Scope == scope && computerManagementCommandKey(grant.Command) == key && (reason == "" || grant.Scope == "once") {
				if consume && grant.Scope == "once" {
					s.Grants = append(s.Grants[:i], s.Grants[i+1:]...)
				}
				return grant, nil
			}
		}
	}
	if reason != "" {
		return computerManagementGrant{}, errors.New("this sensitive operation needs fresh Allow Once approval")
	}
	for _, grant := range grants {
		if computerManagementCommandKey(grant.Command) == key {
			return grant, nil
		}
	}
	return computerManagementGrant{}, errors.New("this exact command has not been approved for this project")
}
