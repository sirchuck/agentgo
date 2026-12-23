package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const cmmMaxTextBytes = 1 << 20
const cmmMaxDirectoryEntries = 200

var cmmFileOperationSlot = make(chan struct{}, 1)

type cmmFileOperation struct {
	Action           string `json:"action"`
	FolderID         string `json:"folderId"`
	Path             string `json:"path"`
	Content          string `json:"content,omitempty"`
	ExpectedRevision string `json:"expectedRevision,omitempty"`
	Source           string `json:"source,omitempty"`
}
type cmmFileEntry struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Bytes int64  `json:"bytes"`
}
type cmmFileReview struct {
	ID             string `json:"id"`
	FolderID       string `json:"folderId"`
	FolderPath     string `json:"folderPath"`
	Path           string `json:"path"`
	Operation      string `json:"operation"`
	Content        string `json:"content,omitempty"`
	BeforeRevision string `json:"beforeRevision"`
	AfterRevision  string `json:"afterRevision,omitempty"`
	Existed        bool   `json:"existed"`
	Sensitive      bool   `json:"sensitive"`
	Reason         string `json:"reason"`
	Bytes          int64  `json:"bytes"`
	BeforeBytes    int64  `json:"beforeBytes"`
	CreatedAt      string `json:"createdAt"`
	ExpiresAt      string `json:"expiresAt"`
	Source         string `json:"source"`
	Identity       string `json:"-"`
}
type cmmFileResult struct {
	OperationID      string         `json:"operationId,omitempty"`
	Action           string         `json:"action"`
	FolderID         string         `json:"folderId"`
	Path             string         `json:"path"`
	Status           string         `json:"status"`
	Content          string         `json:"content,omitempty"`
	Revision         string         `json:"revision,omitempty"`
	Bytes            int64          `json:"bytes"`
	Entries          []cmmFileEntry `json:"entries,omitempty"`
	Truncated        bool           `json:"truncated,omitempty"`
	BackupID         string         `json:"backupId,omitempty"`
	ApprovalRequired bool           `json:"approvalRequired,omitempty"`
	Request          *cmmFileReview `json:"request,omitempty"`
	Warning          string         `json:"warning,omitempty"`
	Error            string         `json:"error,omitempty"`
}
type cmmFileRequest struct {
	Project          string `json:"project"`
	Generation       string `json:"generation"`
	Action           string `json:"action"`
	FolderID         string `json:"folderId,omitempty"`
	Path             string `json:"path,omitempty"`
	Operation        string `json:"operation,omitempty"`
	Content          string `json:"content,omitempty"`
	ExpectedRevision string `json:"expectedRevision,omitempty"`
	RequestID        string `json:"requestId,omitempty"`
}

func cmmRelativeFilePath(value string, allowRoot bool) (string, error) {
	if value == "" && allowRoot {
		return ".", nil
	}
	if len(value) > 1024 || !utf8.ValidString(value) || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\x00\r\n:*?\"<>|") || filepath.IsAbs(value) || filepath.VolumeName(value) != "" {
		return "", errors.New("use a relative file path inside the selected folder")
	}
	if runtime.GOOS != "windows" && strings.Contains(value, "\\") {
		return "", errors.New("use forward slashes for this host's relative paths")
	}
	for _, r := range value {
		if r < 32 || r == 127 {
			return "", errors.New("control characters are not supported in host file paths")
		}
	}
	normalized := strings.ReplaceAll(value, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." || part == "" {
			return "", errors.New("relative paths cannot contain parent traversal or empty components")
		}
		if runtime.GOOS == "windows" {
			if strings.HasSuffix(part, ".") && part != "." || strings.HasSuffix(part, " ") {
				return "", errors.New("Windows paths cannot end in a dot or space")
			}
			stem := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
			if stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" || stem == "CONIN$" || stem == "CONOUT$" || len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9' {
				return "", errors.New("Windows device names are not file targets")
			}
			if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
				suffix := stem[3:]
				if suffix == "¹" || suffix == "²" || suffix == "³" {
					return "", errors.New("Windows device names are not file targets")
				}
			}
		}
	}
	clean := filepath.Clean(filepath.FromSlash(normalized))
	if clean == "." && !allowRoot {
		return "", errors.New("select a file or new subfolder; the authorized root cannot be changed")
	}
	return clean, nil
}
func cmmRevision(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func cmmSensitiveFileReason(path, action string) string {
	if action == "delete" {
		return "Deleting a file needs fresh approval for this exact file and revision."
	}
	lower := strings.ToLower(filepath.ToSlash(path))
	parts := strings.Split(lower, "/")
	base := strings.ToLower(filepath.Base(path))
	for _, part := range parts {
		switch part {
		case ".ssh", ".aws", ".azure", ".gnupg", ".kube", "credentials", "secrets", "keychains":
			return "This path may contain credentials or security settings; access needs fresh approval."
		}
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == "id_rsa" || base == "id_ed25519" || strings.Contains(base, "credential") || strings.Contains(base, "secret") || strings.HasSuffix(base, ".key") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".pfx") || strings.HasSuffix(base, ".p12") {
		return "This file may contain credentials or secrets; access needs fresh approval."
	}
	for _, prefix := range []string{"/etc/", "/boot/", "/usr/", "/bin/", "/sbin/", "/lib/", "/lib64/", "/var/lib/"} {
		if strings.HasPrefix(lower, prefix) {
			return "This is a system file; access needs fresh approval."
		}
	}
	if runtime.GOOS == "windows" {
		for _, root := range []string{os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData")} {
			if root != "" && computerManagementPathContains(root, path) {
				return "This is a system or installed-application location; access needs fresh approval."
			}
		}
	}
	if action == "write" {
		switch strings.ToLower(filepath.Ext(base)) {
		case ".exe", ".dll", ".sys", ".so", ".dylib", ".msi", ".bat", ".cmd", ".ps1", ".sh", ".vbs", ".reg", ".desktop", ".service":
			return "Changing an executable, script, or system integration file needs fresh approval."
		}
	}
	return ""
}

// os.Root prevents path traversal outside the granted directory. We additionally
// reject links, special files, nonlocal mounts and hard-linked files. Identity
// and content revisions protect against a stale editor or replaced root.
func (a *App) cmmOpenFileRoot(grant cmmFolderGrant) (*os.Root, error) {
	if err := cmmRejectLinkedPath(grant.Path); err != nil {
		return nil, err
	}
	root, err := cmmOpenHostRoot(grant.Path)
	if err != nil {
		return nil, errors.New("the authorized folder cannot be opened")
	}
	fail := func(err error) (*os.Root, error) { root.Close(); return nil, err }
	f, err := root.Open(".")
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if err = cmmCheckFileHandle(f, info); err != nil {
		return fail(err)
	}
	identity, err := cmmFileHandleIdentity(f)
	if err != nil || identity != grant.RootIdentity {
		return fail(errors.New("the authorized folder was replaced; grant access again"))
	}
	actual, err := cmmFileHandlePath(f)
	if err != nil {
		return fail(err)
	}
	if err = a.cmmCheckProtectedFilePath(actual, true); err != nil {
		return fail(err)
	}
	if !computerManagementPathEqual(actual, grant.Path) {
		return fail(errors.New("the authorized folder moved or changed location; grant access again"))
	}
	return root, nil
}
func (a *App) cmmValidateOpenRoot(root *os.Root, grant cmmFolderGrant) error {
	f, err := root.Open(".")
	if err != nil {
		return errors.New("the authorized root cannot be verified")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err = cmmCheckFileHandle(f, info); err != nil {
		return err
	}
	actual, err := cmmFileHandlePath(f)
	if err != nil {
		return err
	}
	if !computerManagementPathEqual(actual, grant.Path) {
		return errors.New("the authorized folder moved; review access again")
	}
	if err = a.cmmCheckProtectedFilePath(actual, true); err != nil {
		return err
	}
	identity, err := cmmFileHandleIdentity(f)
	if err != nil || identity != grant.RootIdentity {
		return errors.New("the authorized folder identity changed")
	}
	return nil
}

func (a *App) cmmInspectRelative(root *os.Root, grant cmmFolderGrant, relative string, allowMissing bool) (os.FileInfo, error) {
	parts := strings.Split(relative, string(filepath.Separator))
	current := ""
	for i, part := range parts {
		if current == "" {
			current = part
		} else {
			current = filepath.Join(current, part)
		}
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) && allowMissing && i == len(parts)-1 {
			return nil, nil
		}
		if err != nil {
			return nil, errors.New("the requested file or parent folder does not exist or cannot be inspected")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("symbolic links and junctions are not direct file targets")
		}
		absolute := filepath.Join(grant.Path, current)
		if err = a.cmmCheckProtectedFilePath(absolute, info.IsDir()); err != nil {
			return nil, err
		}
		if err = cmmCheckLocalFilePath(absolute, info); err != nil {
			return nil, err
		}
		if i < len(parts)-1 && !info.IsDir() {
			return nil, errors.New("a parent path is not a directory")
		}
		if i == len(parts)-1 {
			return info, nil
		}
	}
	return nil, errors.New("invalid file path")
}
func (a *App) cmmValidateOpenedFile(f *os.File, grant cmmFolderGrant, relative string, expected os.FileInfo) (os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err = cmmCheckFileHandle(f, expected); err != nil {
		return nil, err
	}
	actual, err := cmmFileHandlePath(f)
	if err != nil {
		return nil, err
	}
	if !computerManagementPathContains(grant.Path, actual) || !computerManagementPathEqual(actual, filepath.Join(grant.Path, relative)) {
		return nil, errors.New("the opened file changed location or does not match the selected path")
	}
	if err = a.cmmCheckProtectedFilePath(actual, info.IsDir()); err != nil {
		return nil, err
	}
	if err = cmmCheckLocalFilePath(actual, info); err != nil {
		return nil, err
	}
	return info, nil
}
func cmmReadOpened(f *os.File) ([]byte, error) {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > cmmMaxTextBytes {
		return nil, errors.New("direct file access supports regular text files up to 1 MiB")
	}
	if _, err = f.Seek(0, 0); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, cmmMaxTextBytes+1))
	if err != nil {
		return nil, errors.New("the file could not be read")
	}
	if len(data) > cmmMaxTextBytes || !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
		return nil, errors.New("direct file access supports UTF-8 text files up to 1 MiB")
	}
	after, err := f.Stat()
	if err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return nil, errors.New("the file changed while it was read; read it again")
	}
	return data, nil
}
func (a *App) cmmFileReviewLocked(grant cmmFolderGrant, op cmmFileOperation, revision, identity string, beforeBytes int64, reason string) (*cmmFileReview, error) {
	s := &a.computerManagementState
	for _, r := range s.PendingFiles {
		if r.FolderID == op.FolderID && r.Path == op.Path && r.Operation == op.Action && r.Content == op.Content && r.BeforeRevision == revision && r.Identity == identity {
			return &r, nil
		}
	}
	if len(s.PendingFiles) >= 4 {
		return nil, errors.New("close or answer an existing file review before adding another")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	sensitive := reason != ""
	if reason == "" {
		reason = "Review this direct file change before applying it to the host folder."
	}
	r := cmmFileReview{ID: id, FolderID: op.FolderID, FolderPath: grant.Path, Path: op.Path, Operation: op.Action, Content: op.Content, BeforeRevision: revision, Existed: revision != "missing", Sensitive: sensitive, Reason: reason, Bytes: int64(len(op.Content)), BeforeBytes: beforeBytes, CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano), Source: op.Source, Identity: identity}
	if op.Action == "write" {
		r.AfterRevision = cmmRevision([]byte(op.Content))
	}
	s.PendingFiles = append(s.PendingFiles, r)
	return &r, nil
}
func (a *App) cmmRememberFileOutcomeLocked(result cmmFileResult) {
	result.Content = ""
	result.Entries = nil
	result.Request = nil
	s := &a.computerManagementState
	s.FileOutcomes = append(s.FileOutcomes, result)
	if len(s.FileOutcomes) > 40 {
		s.FileOutcomes = s.FileOutcomes[len(s.FileOutcomes)-40:]
	}
}
func (a *App) cmmFileOutcomes(project, lease, generation string) []cmmFileResult {
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	s := a.computerManagementState
	if s.Project != project || s.Lease != lease || s.Generation != generation {
		return nil
	}
	return append([]cmmFileResult{}, s.FileOutcomes...)
}
func (a *App) cmmExecuteFileOperation(ctx context.Context, project, lease, generation string, op cmmFileOperation) (cmmFileResult, error) {
	return a.cmmRunFileOperation(ctx, project, lease, generation, op, false, "")
}
func (a *App) cmmPrepareFileOperation(ctx context.Context, project, lease, generation string, op cmmFileOperation) (cmmFileResult, error) {
	return a.cmmRunFileOperation(ctx, project, lease, generation, op, true, "")
}

func (a *App) cmmRunFileOperation(ctx context.Context, project, lease, generation string, op cmmFileOperation, prepare bool, approvedID string) (result cmmFileResult, returnErr error) {
	result = cmmFileResult{Action: op.Action, FolderID: op.FolderID, Path: op.Path, Status: "denied"}
	// Audit only an authenticated active project/lease context. Invalid folder
	// IDs, malformed paths and stale revisions are still recorded as denials.
	a.sessionResetMu.Lock()
	a.computerManagementMu.Lock()
	snapshot := a.computerManagementState
	session, exists := a.activeSessionSnapshot()
	auditFolderPath := ""
	auditContext := exists && session.SessionID == lease && session.ActiveProject == project && snapshot.Project == project && snapshot.Lease == lease && snapshot.Generation == generation
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	operationID, idErr := newActiveSessionID()
	if idErr != nil {
		return result, idErr
	}
	if approvedID != "" {
		operationID = approvedID
	}
	result.OperationID = operationID
	if op.Source != "user" {
		op.Source = "builder"
	}
	defer func() {
		if returnErr != nil {
			result.Content = ""
			result.Entries = nil
		}
		if returnErr == nil || !auditContext {
			return
		}
		if errors.Is(returnErr, context.Canceled) || errors.Is(returnErr, context.DeadlineExceeded) {
			result.Status = "cancelled"
		}
		_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: operationID, Action: op.Action, FolderID: op.FolderID, Path: op.Path, FolderPath: auditFolderPath, Result: result.Status, ErrorCode: "file_operation_failed", BackupID: result.BackupID, Source: op.Source})
		a.computerManagementMu.Lock()
		defer a.computerManagementMu.Unlock()
		current := &a.computerManagementState
		if current.Project == project && current.Lease == lease && current.Generation == generation {
			a.cmmRememberFileOutcomeLocked(result)
		}
	}()

	if !cmmDirectFilesSupported() {
		return result, errors.New("direct Computer Management files are supported on Windows and Linux in this phase")
	}
	switch op.Action {
	case "list", "read", "write", "mkdir", "delete":
	default:
		return result, errors.New("unknown direct file operation")
	}
	if len(op.Content) > cmmMaxTextBytes || !utf8.ValidString(op.Content) || strings.ContainsRune(op.Content, 0) {
		return result, errors.New("file content must be UTF-8 text up to 1 MiB")
	}
	relative, err := cmmRelativeFilePath(op.Path, op.Action == "list")
	if err != nil {
		return result, err
	}
	op.Path = relative
	result.Path = relative
	if op.Source != "user" {
		op.Source = "builder"
	}
	// Only this trusted browser entry point can supply approvedID. A model never
	// receives a method which turns a request identifier into user approval.
	select {
	case cmmFileOperationSlot <- struct{}{}:
		defer func() { <-cmmFileOperationSlot }()
	case <-ctx.Done():
		return result, ctx.Err()
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	a.sessionResetMu.Lock()
	a.computerManagementMu.Lock()
	grant, err := a.cmmAuthorizeFolderLocked(project, lease, generation, op.FolderID, op.Action, false)
	var approved cmmFileReview
	if err == nil && approvedID != "" {
		found := false
		for _, r := range a.computerManagementState.PendingFiles {
			if r.ID == approvedID {
				approved = r
				found = true
				break
			}
		}
		if !found {
			err = errors.New("this file review expired or was already answered")
		}
	}
	if err != nil {
		a.computerManagementMu.Unlock()
		a.sessionResetMu.Unlock()
		return result, err
	}
	auditFolderPath = grant.Path
	runCtx, cancel := context.WithCancel(ctx)
	key := "cmm-file:" + operationID
	a.mu.Lock()
	a.setActiveCancelLocked(key, project, key, cancel)
	a.mu.Unlock()
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	defer func() { cancel(); a.mu.Lock(); a.clearActiveCancelLocked(key, key); a.mu.Unlock() }()
	root, err := a.cmmOpenFileRoot(grant)
	if err != nil {
		return result, err
	}
	defer root.Close()
	info, err := a.cmmInspectRelative(root, grant, relative, op.Action == "write" || op.Action == "mkdir")
	if err != nil {
		return result, err
	}
	if err = runCtx.Err(); err != nil {
		return result, err
	}
	if op.Action == "list" {
		if info == nil || !info.IsDir() {
			return result, errors.New("select a directory to list")
		}
		dir, err := root.OpenFile(relative, cmmFileOpenFlags(os.O_RDONLY), 0)
		if err != nil {
			return result, errors.New("the directory cannot be opened")
		}
		defer dir.Close()
		if _, err = a.cmmValidateOpenedFile(dir, grant, relative, info); err != nil {
			return result, err
		}
		entries, err := dir.ReadDir(cmmMaxDirectoryEntries + 1)
		if err != nil && err != io.EOF {
			return result, errors.New("the directory cannot be read")
		}
		result.Truncated = len(entries) > cmmMaxDirectoryEntries
		if result.Truncated {
			entries = entries[:cmmMaxDirectoryEntries]
		}
		result.Entries = []cmmFileEntry{}
		for _, entry := range entries {
			item := cmmFileEntry{Name: entry.Name(), Kind: "blocked"}
			ei, e := entry.Info()
			if e == nil {
				item.Bytes = ei.Size()
				if ei.IsDir() {
					item.Kind = "directory"
				} else if ei.Mode().IsRegular() {
					item.Kind = "file"
				}
				if ei.Mode()&os.ModeSymlink != 0 || cmmCheckLocalFilePath(filepath.Join(grant.Path, relative, entry.Name()), ei) != nil {
					item.Kind = "blocked"
				}
			}
			result.Entries = append(result.Entries, item)
		}
		sort.Slice(result.Entries, func(i, j int) bool {
			if result.Entries[i].Kind != result.Entries[j].Kind {
				order := map[string]int{"directory": 0, "file": 1, "blocked": 2}
				return order[result.Entries[i].Kind] < order[result.Entries[j].Kind]
			}
			return strings.ToLower(result.Entries[i].Name) < strings.ToLower(result.Entries[j].Name)
		})
		if err = a.cmmValidateOpenRoot(root, grant); err != nil {
			return result, err
		}
		if err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: operationID, Action: op.Action, FolderID: grant.ID, FolderPath: grant.Path, Path: relative, Result: "intent", Source: op.Source}); err != nil {
			return result, errors.New("the activity record could not be saved; no directory contents were returned")
		}
		if err = a.cmmFinishFileAdmission(runCtx, project, lease, generation, grant, op, operationID, "", true); err != nil {
			return result, err
		}
		result.Status = "completed"
		_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: operationID, Action: op.Action, FolderID: grant.ID, FolderPath: grant.Path, Path: relative, Result: "completed", Source: op.Source})
		return result, nil
	}
	var f *os.File
	var before []byte
	revision := "missing"
	identity := ""
	if info != nil {
		if !info.Mode().IsRegular() {
			return result, errors.New("only regular text files can be read, replaced, or deleted")
		}
		if op.Action == "mkdir" {
			return result, errors.New("that path already exists")
		}
		if (op.Action == "write" || op.Action == "delete") && !grant.Read {
			return result, errors.New("changing an existing file requires Read and Write in the same folder permission")
		}
		flags := os.O_RDONLY
		if op.Action == "write" && !prepare {
			flags = os.O_RDWR
		}
		f, err = root.OpenFile(relative, cmmFileOpenFlags(flags), 0)
		if err != nil {
			return result, errors.New("the selected file cannot be opened")
		}
		defer f.Close()
		if _, err = a.cmmValidateOpenedFile(f, grant, relative, info); err != nil {
			return result, err
		}
		identity, err = cmmFileHandleIdentity(f)
		if err != nil {
			return result, err
		}
		before, err = cmmReadOpened(f)
		if err != nil {
			return result, err
		}
		revision = cmmRevision(before)
	}
	if (op.Action == "write" || op.Action == "delete") && (op.ExpectedRevision == "" || op.ExpectedRevision != revision) {
		return result, errors.New("the file changed or no current revision was supplied; read it again before changing it")
	}
	if op.Action == "read" && info == nil || op.Action == "delete" && info == nil {
		return result, errors.New("the requested file does not exist")
	}
	reason := cmmSensitiveFileReason(filepath.Join(grant.Path, relative), op.Action)
	if approvedID != "" {
		if approved.FolderID != op.FolderID || approved.Path != relative || approved.Operation != op.Action || approved.Content != op.Content || approved.BeforeRevision != revision || approved.Identity != identity {
			return result, errors.New("the file or requested change no longer matches the reviewed operation; review it again")
		}
	} else if prepare || reason != "" {
		a.sessionResetMu.Lock()
		a.computerManagementMu.Lock()
		_, err = a.cmmAuthorizeFolderLocked(project, lease, generation, op.FolderID, op.Action, false)
		var review *cmmFileReview
		if err == nil {
			review, err = a.cmmFileReviewLocked(grant, op, revision, identity, int64(len(before)), reason)
		}
		a.computerManagementMu.Unlock()
		a.sessionResetMu.Unlock()
		if err != nil {
			return result, err
		}
		if err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: review.ID, Action: op.Action, FolderID: grant.ID, FolderPath: grant.Path, Path: relative, Result: "awaiting_approval", Source: op.Source, Bytes: int64(len(op.Content))}); err != nil {
			return result, err
		}
		result.OperationID = review.ID
		result.Status = "awaiting_approval"
		result.ApprovalRequired = true
		result.Request = review
		return result, nil
	}
	if op.Action == "read" {
		if err = a.cmmValidateOpenRoot(root, grant); err != nil {
			return result, err
		}
		if _, err = a.cmmValidateOpenedFile(f, grant, relative, info); err != nil {
			return result, err
		}
		if err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: operationID, Action: op.Action, FolderID: grant.ID, FolderPath: grant.Path, Path: relative, Result: "intent", Source: op.Source}); err != nil {
			return result, errors.New("the activity record could not be saved; no file contents were returned")
		}
		if err = a.cmmFinishFileAdmission(runCtx, project, lease, generation, grant, op, operationID, approvedID, true); err != nil {
			return result, err
		}
		result.Status = "completed"
		result.Content = string(before)
		result.Revision = revision
		result.Bytes = int64(len(before))
		a.cmmRecordFileCompletion(project, lease, generation, grant, op, &result, approvedID != "")
		return result, nil
	}
	if err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: operationID, Action: op.Action, FolderID: grant.ID, FolderPath: grant.Path, Path: relative, Result: "intent", Source: op.Source, Bytes: int64(len(op.Content))}); err != nil {
		return result, errors.New("the activity record could not be saved; no file change was made")
	}
	if info != nil {
		result.BackupID, err = a.cmmBackupHostFile(project, filepath.Join(grant.Path, relative), before)
		if err != nil {
			return result, err
		}
	}
	if err = runCtx.Err(); err != nil {
		return result, err
	}
	// Reinspect after backup, then authorize and consume a one-time grant at the
	// final admission point. Revalidation does not retain a session lock across I/O.
	current, err := a.cmmInspectRelative(root, grant, relative, op.Action == "write" || op.Action == "mkdir")
	if err != nil {
		return result, err
	}
	if info == nil && current != nil {
		return result, errors.New("the target appeared after review; no file was overwritten")
	}
	if info != nil {
		if current == nil || !os.SameFile(info, current) {
			return result, errors.New("the selected file was replaced; review it again")
		}
		after, err := cmmReadOpened(f)
		if err != nil || cmmRevision(after) != revision {
			return result, errors.New("the selected file changed; review it again")
		}
		if _, err = a.cmmValidateOpenedFile(f, grant, relative, info); err != nil {
			return result, err
		}
	}
	if err = a.cmmValidateOpenRoot(root, grant); err != nil {
		return result, err
	}
	if err = a.cmmFinishFileAdmission(runCtx, project, lease, generation, grant, op, operationID, approvedID, true); err != nil {
		return result, err
	}
	if err = runCtx.Err(); err != nil {
		return result, err
	}
	switch op.Action {
	case "mkdir":
		err = root.Mkdir(relative, 0700)
	case "write":
		data := []byte(op.Content)
		if info == nil {
			f, err = root.OpenFile(relative, cmmFileOpenFlags(os.O_WRONLY|os.O_CREATE|os.O_EXCL), 0600)
			if err == nil {
				defer f.Close()
				if _, err = a.cmmValidateOpenedFile(f, grant, relative, info); err == nil {
					err = cmmWriteOpened(f, data)
				}
				if err != nil {
					result.Status = "partial"
				}
			}
		} else {
			err = cmmWriteOpened(f, data)
			if err != nil {
				if rollbackErr := cmmWriteOpened(f, before); rollbackErr != nil {
					result.Status = "partial"
					result.Warning = "The write and restoration both failed; use the recorded backup to recover the file."
				} else {
					result.Status = "restored"
					result.Warning = "The write failed; the original content was restored from the in-memory snapshot."
				}
			}
		}
		if err == nil {
			result.Revision = cmmRevision(data)
			result.Bytes = int64(len(data))
		}
	case "delete":
		// Remove only a single regular file. os.Root never traverses outside this
		// approved folder; there is deliberately no recursive-delete operation.
		err = root.Remove(relative)
		if err == nil {
			result.Revision = "missing"
		}
	}
	if err != nil {
		if result.Status == "denied" {
			result.Status = "failed"
		}
		return result, fmt.Errorf("the file operation failed: %s", cmmSafeIOError(err))
	}
	result.Status = "completed"
	a.cmmRecordFileCompletion(project, lease, generation, grant, op, &result, approvedID != "")
	return result, nil
}
func cmmWriteOpened(f *os.File, data []byte) error {
	n, err := f.WriteAt(data, 0)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	if err = f.Truncate(int64(len(data))); err != nil {
		return err
	}
	return f.Sync()
}
func cmmSafeIOError(err error) string {
	if errors.Is(err, os.ErrPermission) {
		return "the operating system denied access"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "the target is no longer available"
	}
	if errors.Is(err, os.ErrExist) {
		return "the target already exists"
	}
	return "the operating system could not complete the requested change"
}
func (a *App) cmmFinishFileAdmission(ctx context.Context, project, lease, generation string, grant cmmFolderGrant, op cmmFileOperation, id, approvedID string, consume bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	current, err := a.cmmAuthorizeFolderLocked(project, lease, generation, grant.ID, op.Action, false)
	if err != nil {
		return err
	}
	if current.RootIdentity != grant.RootIdentity || current.Read != grant.Read || current.Write != grant.Write || !computerManagementPathEqual(current.Path, grant.Path) {
		return errors.New("folder permissions changed before the operation")
	}
	if approvedID != "" {
		idx := -1
		for i, r := range a.computerManagementState.PendingFiles {
			if r.ID == approvedID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return errors.New("the file review expired or was dismissed")
		}
		a.computerManagementState.PendingFiles = append(a.computerManagementState.PendingFiles[:idx], a.computerManagementState.PendingFiles[idx+1:]...)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	_, err = a.cmmAuthorizeFolderLocked(project, lease, generation, grant.ID, op.Action, consume)
	return err
}
func (a *App) cmmRecordFileCompletion(project, lease, generation string, grant cmmFolderGrant, op cmmFileOperation, result *cmmFileResult, approved bool) {
	if err := a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: result.OperationID, Action: op.Action, FolderID: op.FolderID, FolderPath: grant.Path, Path: op.Path, Result: result.Status, BackupID: result.BackupID, Source: op.Source, Bytes: result.Bytes}); err != nil {
		result.Warning = "The file operation completed, but its completion record could not be saved. Do not repeat the change."
	}
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	s := &a.computerManagementState
	if s.Project == project && s.Lease == lease && s.Generation == generation {
		a.cmmRememberFileOutcomeLocked(*result)
		if approved && op.Action == "read" && op.Source == "builder" {
			copy := *result
			if len(copy.Content) > 32<<10 {
				copy.Content = copy.Content[:32<<10]
				for !utf8.ValidString(copy.Content) {
					copy.Content = copy.Content[:len(copy.Content)-1]
				}
				copy.Truncated = true
				copy.Warning = "Only the first 32 KiB of the approved file is included in this model receipt."
			}
			s.ApprovedFileReads = append(s.ApprovedFileReads, cmmApprovedFileRead{Result: copy, ExpiresAt: time.Now().Add(computerManagementReviewLifetime).Format(time.RFC3339Nano)})
			if len(s.ApprovedFileReads) > 4 {
				s.ApprovedFileReads = s.ApprovedFileReads[len(s.ApprovedFileReads)-4:]
			}
		}
	}
}

func (a *App) handleComputerManagementFiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req cmmFileRequest
	if !cmmDecodeJSON(w, r, &req, 2<<20) {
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
	err := a.cmmValidateContextLocked(project, lease, req.Generation)
	if req.Project != project {
		err = errors.New("the active project changed")
	}
	if busy && req.Action != "dismiss" {
		err = errors.New("wait for active work before using direct file controls")
	}
	a.computerManagementPruneLocked()
	op := cmmFileOperation{Action: req.Action, FolderID: req.FolderID, Path: req.Path, Content: req.Content, ExpectedRevision: req.ExpectedRevision, Source: "user"}
	if req.Action == "prepare" {
		op.Action = req.Operation
	}
	approvedID := ""
	if err == nil && req.Action == "execute" {
		found := false
		for _, review := range a.computerManagementState.PendingFiles {
			if review.ID == req.RequestID {
				op = cmmFileOperation{Action: review.Operation, FolderID: review.FolderID, Path: review.Path, Content: review.Content, ExpectedRevision: review.BeforeRevision, Source: review.Source}
				approvedID = review.ID
				found = true
				break
			}
		}
		if !found {
			err = errors.New("this file review expired or was already answered")
		}
	}
	if err == nil && req.Action == "dismiss" {
		found := false
		for i, review := range a.computerManagementState.PendingFiles {
			if review.ID == req.RequestID {
				a.computerManagementState.PendingFiles = append(a.computerManagementState.PendingFiles[:i], a.computerManagementState.PendingFiles[i+1:]...)
				a.cmmRememberFileOutcomeLocked(cmmFileResult{OperationID: review.ID, Action: review.Operation, FolderID: review.FolderID, Path: review.Path, Status: "denied"})
				_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: review.ID, Action: review.Operation, FolderID: review.FolderID, FolderPath: review.FolderPath, Path: review.Path, Result: "denied", Source: "user"})
				found = true
				break
			}
		}
		if !found {
			err = errors.New("this file review is no longer pending")
		}
	}
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	var result cmmFileResult
	switch req.Action {
	case "list", "read":
		result, err = a.cmmExecuteFileOperation(r.Context(), project, lease, req.Generation, op)
	case "prepare":
		if op.Action != "write" && op.Action != "mkdir" && op.Action != "delete" {
			err = errors.New("only file changes use this review form")
		} else {
			result, err = a.cmmPrepareFileOperation(r.Context(), project, lease, req.Generation, op)
		}
	case "execute":
		result, err = a.cmmRunFileOperation(r.Context(), project, lease, req.Generation, op, false, approvedID)
	case "dismiss":
	default:
		err = errors.New("unknown direct file request")
	}
	a.sessionResetMu.Lock()
	a.computerManagementMu.Lock()
	state, _ := a.computerManagementResponseLocked(a.cmmFileWorkBusyLocked(1))
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error(), "state": state, "result": result})
		return
	}
	response := map[string]any{"ok": true, "state": state, "result": result}
	if result.Request != nil {
		response["request"] = result.Request
	}
	writeJSON(w, 200, response)
}

// Approved model reads are delivered once on resume without re-reading a file or
// persisting its contents in logs. Four bounded receipts use at most 128 KiB.
type cmmApprovedFileRead struct {
	Result    cmmFileResult
	ExpiresAt string
}

func (a *App) cmmTakeApprovedFileReads(project, lease, generation string) []cmmFileResult {
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if a.cmmValidateContextLocked(project, lease, generation) != nil {
		return nil
	}
	s := &a.computerManagementState
	out := []cmmFileResult{}
	for _, receipt := range s.ApprovedFileReads {
		if !computerManagementExpired(receipt.ExpiresAt, time.Now()) {
			out = append(out, receipt.Result)
		}
	}
	s.ApprovedFileReads = nil
	return out
}
