package main

// Folder permissions are independent of the command library. Only user browser
// requests can approve a scope; models can create a pending request only.
import (
	"context"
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

const cmmMaxFolders = 64

type cmmFolderGrant struct {
	ID           string `json:"id"`
	Path         string `json:"path"`
	Read         bool   `json:"read"`
	Write        bool   `json:"write"`
	Scope        string `json:"scope"`
	RootIdentity string `json:"rootIdentity"`
	CreatedAt    string `json:"createdAt"`
	ExpiresAt    string `json:"expiresAt,omitempty"`
}
type cmmFolderReview struct {
	ID            string   `json:"id"`
	Path          string   `json:"path"`
	Read          bool     `json:"read"`
	Write         bool     `json:"write"`
	RootIdentity  string   `json:"rootIdentity"`
	AllowedScopes []string `json:"allowedScopes"`
	CreatedAt     string   `json:"createdAt"`
	ExpiresAt     string   `json:"expiresAt"`
	Source        string   `json:"source,omitempty"`
}
type cmmFolderStore struct {
	Version int              `json:"version"`
	Project string           `json:"project"`
	Folders []cmmFolderGrant `json:"folders"`
}
type cmmFolderRequest struct {
	Project    string `json:"project"`
	Generation string `json:"generation"`
	Action     string `json:"action"`
	Path       string `json:"path,omitempty"`
	Read       bool   `json:"read,omitempty"`
	Write      bool   `json:"write,omitempty"`
	RequestID  string `json:"requestId,omitempty"`
	GrantID    string `json:"grantId,omitempty"`
	Scope      string `json:"scope,omitempty"`
}

func cmmDecodeJSON(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		http.Error(w, "Computer Management requires a JSON request", 415)
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		http.Error(w, "Invalid or oversized Computer Management request", 400)
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		http.Error(w, "Send one Computer Management request at a time", 400)
		return false
	}
	return true
}
func (a *App) cmmFolderStorePath(project string) (string, error) {
	root, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(root, "computer-management-folders.json")
}
func (a *App) cmmLoadFolderGrants(project string) ([]cmmFolderGrant, error) {
	path, err := a.cmmFolderStorePath(project)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return []cmmFolderGrant{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var store cmmFolderStore
	d := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	d.DisallowUnknownFields()
	if d.Decode(&store) != nil {
		return nil, errors.New("the saved folder permissions are invalid; no permissions were loaded")
	}
	var extra any
	if d.Decode(&extra) != io.EOF || store.Version != 1 || store.Project != project || len(store.Folders) > cmmMaxFolders {
		return nil, errors.New("the saved folder permissions do not match this project")
	}
	ids := map[string]bool{}
	for _, g := range store.Folders {
		if g.ID == "" || ids[g.ID] || g.Scope != "always" || (!g.Read && !g.Write) || g.RootIdentity == "" || !filepath.IsAbs(g.Path) || len(g.Path) > 4096 || len(g.RootIdentity) > 200 || g.ExpiresAt != "" {
			return nil, errors.New("the saved folder permissions contain an invalid scope")
		}
		ids[g.ID] = true
	}
	if store.Folders == nil {
		store.Folders = []cmmFolderGrant{}
	}
	return store.Folders, nil
}
func (a *App) cmmSaveFolderGrants(project string, grants []cmmFolderGrant) error {
	if len(grants) > cmmMaxFolders {
		return errors.New("the folder library is full; revoke an unused scope first")
	}
	path, err := a.cmmFolderStorePath(project)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(cmmFolderStore{Version: 1, Project: project, Folders: grants}, "", "  ")
	if err != nil {
		return err
	}
	if len(b) > 1<<20 {
		return errors.New("the folder library exceeds its size limit")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return atomicWriteFile(path, append(b, '\n'), 0600)
}

// The root identity is captured from the opened directory rather than its name.
// It is checked again for every file action so replacing a granted folder does
// not silently grant a replacement directory.
func (a *App) cmmInspectFolder(path string) (string, string, error) {
	canonical, err := computerManagementLocalPath(path)
	if err != nil {
		return "", "", err
	}
	if err = a.cmmCheckProtectedFilePath(canonical, true); err != nil {
		return "", "", err
	}
	if err = cmmRejectLinkedPath(canonical); err != nil {
		return "", "", err
	}
	root, err := cmmOpenHostRoot(canonical)
	if err != nil {
		return "", "", errors.New("the selected folder cannot be opened")
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		return "", "", errors.New("select an existing local directory")
	}
	if err = cmmCheckFileHandle(f, info); err != nil {
		return "", "", err
	}
	actual, err := cmmFileHandlePath(f)
	if err != nil {
		return "", "", err
	}
	if err = a.cmmCheckProtectedFilePath(actual, true); err != nil {
		return "", "", err
	}
	if err = cmmCheckLocalFilePath(actual, info); err != nil {
		return "", "", err
	}
	identity, err := cmmFileHandleIdentity(f)
	return actual, identity, err
}
func cmmRejectLinkedPath(path string) error {
	clean := filepath.Clean(path)
	parts := []string{}
	for p := clean; ; p = filepath.Dir(p) {
		parts = append(parts, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	for i := len(parts) - 1; i >= 0; i-- {
		info, err := os.Lstat(parts[i])
		if err != nil {
			return errors.New("the selected directory cannot be inspected")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("choose the real local folder, not a symbolic link or junction")
		}
		if err = cmmCheckLocalFilePath(parts[i], info); err != nil {
			return err
		}
	}
	return nil
}
func (a *App) cmmMatchContextLocked(project, lease, generation string) error {
	s := &a.computerManagementState
	current, exists := a.activeSessionSnapshot()
	if !exists || current.SessionID != lease || current.ActiveProject != project || a.activeProject() != project || s.Project != project || s.Lease != lease || s.Generation != generation {
		return errors.New("Computer Management consent is not active for this project and Work Session")
	}
	if _, err := a.loadComputerManagementGrants(project); err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	if _, err := a.cmmLoadFolderGrants(project); err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	if _, err := a.cmmLoadNetworkGrants(project); err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	return nil
}
func (a *App) cmmValidateContextLocked(project, lease, generation string) error {
	if err := a.cmmMatchContextLocked(project, lease, generation); err != nil {
		return err
	}
	if !a.computerManagementState.Enabled || !a.computerManagementState.Acknowledged {
		return errors.New("enable Computer Management Mode before accessing host files")
	}
	return nil
}
func (a *App) cmmFolderReviewLocked(path, identity string, read, write bool, source string) (*cmmFolderReview, error) {
	if !read && !write {
		return nil, errors.New("select Read, Write, or both permissions")
	}
	s := &a.computerManagementState
	for _, r := range s.PendingFolders {
		if computerManagementPathEqual(r.Path, path) && r.Read == read && r.Write == write && r.RootIdentity == identity {
			return &r, nil
		}
	}
	if len(s.PendingFolders) >= 16 {
		return nil, errors.New("close an existing folder request first")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	r := cmmFolderReview{ID: id, Path: path, Read: read, Write: write, RootIdentity: identity, AllowedScopes: []string{"once", "session", "always"}, CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano), Source: source}
	s.PendingFolders = append(s.PendingFolders, r)
	return &r, nil
}
func (a *App) cmmRequestFolderAccess(ctx context.Context, project, lease, generation, path string, read, write bool) (review *cmmFolderReview, returnErr error) {
	defer func() {
		if returnErr == nil {
			return
		}
		a.computerManagementMu.Lock()
		s := a.computerManagementState
		valid := s.Project == project && s.Lease == lease && s.Generation == generation
		a.computerManagementMu.Unlock()
		if valid {
			_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "request_folder", Path: path, Result: "denied", ErrorCode: "folder_request_failed", Source: "builder"})
		}
	}()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	canonical, identity, err := a.cmmInspectFolder(path)
	if err != nil {
		return nil, err
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err = a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return nil, err
	}
	a.computerManagementPruneLocked()
	r, err := a.cmmFolderReviewLocked(canonical, identity, read, write, "builder")
	if err != nil {
		return nil, err
	}
	err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: r.ID, Action: "request_folder", Path: canonical, Result: "awaiting_approval", Source: "builder"})
	return r, err
}
func (a *App) cmmApproveFolderLocked(requestID, scope, path, identity string) error {
	s := &a.computerManagementState
	idx := -1
	for i, r := range s.PendingFolders {
		if r.ID == requestID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errors.New("this folder request expired or was already answered")
	}
	r := s.PendingFolders[idx]
	if r.RootIdentity != identity || !computerManagementPathEqual(r.Path, path) {
		return errors.New("the folder changed after review; request access again")
	}
	if scope != "once" && scope != "session" && scope != "always" {
		return errors.New("choose Once, Session, or Always")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	g := cmmFolderGrant{ID: id, Path: r.Path, Read: r.Read, Write: r.Write, RootIdentity: r.RootIdentity, Scope: scope, CreatedAt: now.Format(time.RFC3339Nano)}
	if scope == "once" {
		g.ExpiresAt = now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano)
	}
	if err = a.cmmRecordFileAudit(s.Project, cmmFileAuditEvent{OperationID: r.ID, Action: "approve_folder", FolderID: g.ID, Path: g.Path, Result: scope, Source: "user"}); err != nil {
		return err
	}
	if scope == "always" {
		grants, err := a.cmmLoadFolderGrants(s.Project)
		if err != nil {
			return err
		}
		kept := []cmmFolderGrant{}
		for _, old := range grants {
			if !computerManagementPathEqual(old.Path, g.Path) || old.Read != g.Read || old.Write != g.Write {
				kept = append(kept, old)
			}
		}
		if err = a.cmmSaveFolderGrants(s.Project, append(kept, g)); err != nil {
			return err
		}
	} else {
		if len(s.Folders) >= cmmMaxFolders {
			return errors.New("too many temporary folder grants")
		}
		s.Folders = append(s.Folders, g)
	}
	s.PendingFolders = append(s.PendingFolders[:idx], s.PendingFolders[idx+1:]...)
	return nil
}
func (a *App) cmmRevokeFolderLocked(id string) error {
	s := &a.computerManagementState
	for i, g := range s.Folders {
		if g.ID == id {
			s.Folders = append(s.Folders[:i], s.Folders[i+1:]...)
			return a.cmmRecordFileAudit(s.Project, cmmFileAuditEvent{Action: "revoke_folder", FolderID: id, Path: g.Path, Result: "revoked", Source: "user"})
		}
	}
	grants, err := a.cmmLoadFolderGrants(s.Project)
	if err != nil {
		return err
	}
	for i, g := range grants {
		if g.ID == id {
			if err = a.cmmSaveFolderGrants(s.Project, append(grants[:i], grants[i+1:]...)); err != nil {
				return err
			}
			return a.cmmRecordFileAudit(s.Project, cmmFileAuditEvent{Action: "revoke_folder", FolderID: id, Path: g.Path, Result: "revoked", Source: "user"})
		}
	}
	return errors.New("this folder permission was already revoked or belongs to another project")
}
func (a *App) cmmFolderGrantsLocked() ([]cmmFolderGrant, error) {
	grants, err := a.cmmLoadFolderGrants(a.computerManagementState.Project)
	if err != nil {
		return nil, err
	}
	grants = append(grants, a.computerManagementState.Folders...)
	sort.Slice(grants, func(i, j int) bool { return grants[i].CreatedAt > grants[j].CreatedAt })
	return grants, nil
}
func (a *App) cmmAuthorizeFolderLocked(project, lease, generation, id, action string, consume bool) (cmmFolderGrant, error) {
	if err := a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return cmmFolderGrant{}, err
	}
	a.computerManagementPruneLocked()
	grants, err := a.cmmFolderGrantsLocked()
	if err != nil {
		return cmmFolderGrant{}, err
	}
	for _, g := range grants {
		if g.ID != id {
			continue
		}
		if (action == "read" || action == "list") && !g.Read {
			return g, errors.New("this folder does not have Read permission")
		}
		if (action == "write" || action == "mkdir" || action == "delete") && !g.Write {
			return g, errors.New("this folder does not have Write permission")
		}
		if consume && g.Scope == "once" {
			for i, t := range a.computerManagementState.Folders {
				if t.ID == id {
					a.computerManagementState.Folders = append(a.computerManagementState.Folders[:i], a.computerManagementState.Folders[i+1:]...)
					break
				}
			}
		}
		return g, nil
	}
	return cmmFolderGrant{}, errors.New("this folder permission expired, was revoked, or belongs to another project")
}

func (a *App) handleComputerManagementFolders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req cmmFolderRequest
	if !cmmDecodeJSON(w, r, &req, 64<<10) {
		return
	}
	a.sessionResetMu.Lock()
	project, lease, ok := a.computerManagementRequestContext(w, r)
	if !ok {
		a.sessionResetMu.Unlock()
		return
	}
	busy := a.cmmFileWorkBusyLocked(1)
	a.computerManagementMu.Lock()
	err := a.cmmMatchContextLocked(project, lease, req.Generation)
	defer func() {
		if err != nil {
			_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: req.Action + "_folder", Path: req.Path, FolderID: req.GrantID, OperationID: req.RequestID, Result: "denied", ErrorCode: "folder_permission_failed", Source: "user"})
		}
	}()
	if err == nil && req.Action != "revoke" && req.Action != "dismiss" {
		err = a.cmmValidateContextLocked(project, lease, req.Generation)
	}
	if req.Project != project {
		err = errors.New("the active project changed")
	}
	if busy && req.Action != "revoke" && req.Action != "dismiss" {
		err = errors.New("wait for active work before changing folder permissions")
	}
	if err != nil {
		a.computerManagementMu.Unlock()
		a.sessionResetMu.Unlock()
		http.Error(w, err.Error(), 409)
		return
	}
	a.computerManagementPruneLocked()
	// File-system inspection runs without the session lock, so Stop can enter.
	path := req.Path
	if req.Action == "approve" {
		path = ""
		for _, review := range a.computerManagementState.PendingFolders {
			if review.ID == req.RequestID {
				path = review.Path
				break
			}
		}
		if path == "" {
			err = errors.New("this folder review expired or was already answered")
		}
	}
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	var identity string
	if err == nil && (req.Action == "request" || req.Action == "approve") {
		path, identity, err = a.cmmInspectFolder(path)
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err = a.cmmMatchContextLocked(project, lease, req.Generation); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	a.computerManagementPruneLocked()
	if req.Action != "revoke" && req.Action != "dismiss" {
		if err = a.cmmValidateContextLocked(project, lease, req.Generation); err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		if a.cmmFileWorkBusyLocked(1) {
			http.Error(w, "wait for active work before changing folder permissions", 409)
			return
		}
	}
	var review *cmmFolderReview
	switch req.Action {
	case "request":
		review, err = a.cmmFolderReviewLocked(path, identity, req.Read, req.Write, "user")
		if err == nil {
			err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: review.ID, Action: "request_folder", Path: path, Result: "awaiting_approval", Source: "user"})
		}
	case "approve":
		err = a.cmmApproveFolderLocked(req.RequestID, req.Scope, path, identity)
	case "revoke":
		err = a.cmmRevokeFolderLocked(req.GrantID)
	case "dismiss":
		found := false
		for i, p := range a.computerManagementState.PendingFolders {
			if p.ID == req.RequestID {
				a.computerManagementState.PendingFolders = append(a.computerManagementState.PendingFolders[:i], a.computerManagementState.PendingFolders[i+1:]...)
				_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: p.ID, Action: "request_folder", Path: p.Path, Result: "denied", Source: "user"})
				found = true
				break
			}
		}
		if !found {
			err = errors.New("this folder request is no longer pending")
		}
	default:
		err = errors.New("unknown folder permission action")
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	state, _ := a.computerManagementResponseLocked(a.cmmFileWorkBusyLocked(1))
	response := map[string]any{"ok": true, "state": state}
	if review != nil {
		response["request"] = review
	}
	writeJSON(w, 200, response)
}

// Resolve protected roots through open handles too. On Windows a short-name or
// SUBST alias must not hide AgentGO's installation from final-path checks.
func (a *App) cmmCheckProtectedFilePath(path string, includesChildren bool) error {
	if err := a.computerManagementCheckProtectedPath(path, includesChildren); err != nil {
		return err
	}
	roots := []string{a.appRoot, a.cfg.WorkRoot}
	files := []string{a.configPath, a.modelsPath, a.cfg.TLSKeyFile, a.cfg.TLSCertFile}
	for i, item := range append(roots, files...) {
		if item == "" {
			continue
		}
		f, err := os.OpenFile(item, cmmFileOpenFlags(os.O_RDONLY), 0)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.New("AgentGO's protected paths cannot be verified; host file access is disabled")
		}
		actual, err := cmmFileHandlePath(f)
		f.Close()
		if err != nil {
			return errors.New("AgentGO's protected paths cannot be verified; host file access is disabled")
		}
		isRoot := i < len(roots)
		if (isRoot && computerManagementPathContains(actual, path)) || (!isRoot && computerManagementPathEqual(actual, path)) || includesChildren && computerManagementPathContains(path, actual) {
			return errors.New("AgentGO's installation, internal data and credentials are protected")
		}
	}
	return nil
}
