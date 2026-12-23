package main

// Per-project logging preferences are separate from permission libraries and
// file backups. Turning diagnostics off does not erase previously recorded logs.
import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const cmmMaxLogSegmentBytes int64 = 25 << 20

type cmmActivitySettings struct {
	RetentionDays           int  `json:"retentionDays"`
	MaxMB                   int  `json:"maxMB"`
	SegmentMB               int  `json:"segmentMB"`
	DetailedDiagnostics     bool `json:"detailedDiagnostics"`
	DiagnosticRetentionDays int  `json:"diagnosticRetentionDays"`
}
type cmmActivitySettingsStore struct {
	Version  int                 `json:"version"`
	Project  string              `json:"project"`
	Settings cmmActivitySettings `json:"settings"`
}
type cmmActivitySettingsRequest struct {
	Project    string              `json:"project"`
	Generation string              `json:"generation"`
	Action     string              `json:"action"`
	Settings   cmmActivitySettings `json:"settings"`
}

func cmmDefaultActivitySettings() cmmActivitySettings {
	return cmmActivitySettings{RetentionDays: 30, MaxMB: 50, SegmentMB: 5, DiagnosticRetentionDays: 7}
}
func cmmValidateActivitySettings(s cmmActivitySettings) error {
	if s.RetentionDays < 1 || s.RetentionDays > 365 {
		return errors.New("choose activity retention from 1 to 365 days")
	}
	if s.MaxMB < 5 || s.MaxMB > 500 {
		return errors.New("choose combined activity and diagnostic storage from 5 to 500 MiB")
	}
	if s.SegmentMB < 1 || s.SegmentMB > 25 || s.SegmentMB > s.MaxMB {
		return errors.New("choose log segments from 1 to 25 MiB, no larger than the total storage limit")
	}
	if s.DiagnosticRetentionDays < 1 || s.DiagnosticRetentionDays > 90 {
		return errors.New("choose diagnostic retention from 1 to 90 days")
	}
	return nil
}
func cmmDecodeStrictActivityJSON(raw []byte, target any) error {
	if cmmBuilderUniqueFields(json.NewDecoder(bytes.NewReader(raw)), 0) != nil {
		return errors.New("duplicate or invalid logging setting")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("invalid Computer Management logging settings")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("send one logging settings object")
	}
	return nil
}
func cmmActivitySettingsFieldsPresent(raw []byte) bool {
	var required struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if json.Unmarshal(raw, &required) != nil {
		return false
	}
	for _, key := range []string{"retentionDays", "maxMB", "segmentMB", "detailedDiagnostics", "diagnosticRetentionDays"} {
		value, ok := required.Settings[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return false
		}
	}
	value := string(bytes.TrimSpace(required.Settings["detailedDiagnostics"]))
	return value == "true" || value == "false"
}

func (a *App) cmmLoadActivitySettings(project string) (cmmActivitySettings, error) {
	defaults := cmmDefaultActivitySettings()
	root, err := a.cmmStorageRootMode(project, "settings", false)
	if errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	if err != nil {
		return defaults, errors.New("could not open Computer Management logging settings")
	}
	defer root.Close()
	info, err := root.Lstat("activity.json")
	if errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return defaults, errors.New("the saved Computer Management logging settings are invalid")
	}
	f, err := root.Open("activity.json")
	if err != nil {
		return defaults, errors.New("could not read Computer Management logging settings")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return defaults, errors.New("Computer Management logging settings changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return defaults, errors.New("could not read Computer Management logging settings")
	}
	var store cmmActivitySettingsStore
	if cmmDecodeStrictActivityJSON(raw, &store) != nil || !cmmActivitySettingsFieldsPresent(raw) || store.Version != 1 || store.Project != project || cmmValidateActivitySettings(store.Settings) != nil {
		return defaults, errors.New("the saved Computer Management logging settings are invalid; logging changes are blocked")
	}
	return store.Settings, nil
}

// Prepare and sync outside sessionResetMu. Publishing is one atomic rename in
// an AgentGO-private directory; it is the only disk step at final admission.
func (a *App) cmmPrepareActivitySettings(project string, settings cmmActivitySettings) (commit func() error, cleanup func(), err error) {
	if err = cmmValidateActivitySettings(settings); err != nil {
		return nil, nil, err
	}
	root, err := a.cmmStorageRoot(project, "settings")
	if err != nil {
		return nil, nil, errors.New("could not open private logging settings storage")
	}
	id, err := newActiveSessionID()
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	name := "settings-" + id + ".tmp"
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	raw, err := json.Marshal(cmmActivitySettingsStore{Version: 1, Project: project, Settings: settings})
	if err == nil {
		_, err = file.Write(append(raw, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	cleanup = func() { _ = root.Remove(name); _ = root.Close() }
	if err != nil || closeErr != nil {
		cleanup()
		return nil, nil, errors.New("could not prepare logging settings")
	}
	commit = func() error {
		// The directory name is server-derived. Check it still resolves to the
		// private opened directory before the Go 1.24 path-based atomic rename.
		opened, e := root.Open(".")
		if e != nil {
			return e
		}
		defer opened.Close()
		expected, e := opened.Stat()
		if e != nil {
			return e
		}
		actual, e := os.Stat(root.Name())
		if e != nil || !os.SameFile(expected, actual) {
			return errors.New("logging settings directory changed")
		}
		if e = rejectSymlinkPath(a.cfg.WorkRoot, root.Name()); e != nil {
			return e
		}
		if info, e := root.Lstat("activity.json"); e == nil && !info.Mode().IsRegular() {
			return errors.New("logging settings destination is not a regular file")
		} else if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		return os.Rename(filepath.Join(root.Name(), name), filepath.Join(root.Name(), "activity.json"))
	}
	return commit, cleanup, nil
}
func (a *App) cmmSaveActivitySettings(project string, settings cmmActivitySettings) error {
	cmmStorageMu.Lock()
	defer cmmStorageMu.Unlock()
	if _, err := a.cmmLoadActivitySettings(project); err != nil {
		return err
	}
	commit, cleanup, err := a.cmmPrepareActivitySettings(project, settings)
	if err != nil {
		return err
	}
	defer cleanup()
	if err = commit(); err != nil {
		return err
	}
	return a.cmmPruneLogsLocked(project, settings, 0)
}

var cmmErrActivitySettingsBusy = errors.New("Finish or stop active work before changing logging settings, then reopen this Work Session")
var cmmErrActivitySettingsChanged = errors.New("The Work Session changed; reopen Computer Management before saving logging settings")

// Some legacy folder-audit paths already hold sessionResetMu when acquiring
// cmmStorageMu. Never wait for either lock while holding the other: acquire
// storage first and only try the session lock, returning a reviewable conflict
// if it is occupied. The prepared settings have not been published on failure.
func (a *App) cmmCommitActivitySettings(project, lease, generation string, commit func() error) error {
	cmmStorageMu.Lock()
	defer cmmStorageMu.Unlock()
	if !a.sessionResetMu.TryLock() {
		return cmmErrActivitySettingsBusy
	}
	defer a.sessionResetMu.Unlock()
	current, exists := a.activeSessionSnapshot()
	valid := exists && current.SessionID == lease && current.ActiveProject == project && a.activeProject() == project
	busy := a.cmmFileWorkBusyLocked(1)
	a.computerManagementMu.Lock()
	s := a.computerManagementState
	valid = valid && s.Project == project && s.Lease == lease && s.Generation == generation
	a.computerManagementMu.Unlock()
	if !valid {
		return cmmErrActivitySettingsChanged
	}
	if busy {
		return cmmErrActivitySettingsBusy
	}
	if _, err := a.cmmLoadActivitySettings(project); err != nil {
		return err
	}
	return commit()
}

// Read-only history remains available with CMM Off. Every response still
// belongs to the authenticated active project and browser Work Session.
func (a *App) cmmActivityRequestIdentity(w http.ResponseWriter, r *http.Request, requestedProject, generation string) (string, string, bool) {
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	project, lease, ok := a.computerManagementRequestContext(w, r)
	if !ok {
		return "", "", false
	}
	if requestedProject != project {
		http.Error(w, "The active project changed; reopen Computer Management", 409)
		return "", "", false
	}
	if generation != "" {
		a.computerManagementMu.Lock()
		s := a.computerManagementState
		valid := s.Project == project && s.Lease == lease && s.Generation == generation
		a.computerManagementMu.Unlock()
		if !valid {
			http.Error(w, "The Work Session changed; reopen Computer Management", 409)
			return "", "", false
		}
	}
	return project, lease, true
}
func (a *App) cmmActivityIdentityCurrent(project, lease, generation string) bool {
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	session, exists := a.activeSessionSnapshot()
	if !exists || session.SessionID != lease || session.ActiveProject != project || a.activeProject() != project {
		return false
	}
	if generation != "" {
		a.computerManagementMu.Lock()
		defer a.computerManagementMu.Unlock()
		s := a.computerManagementState
		return s.Project == project && s.Lease == lease && s.Generation == generation
	}
	return true
}
func (a *App) handleComputerManagementActivitySettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	req := cmmActivitySettingsRequest{Project: r.URL.Query().Get("project"), Generation: r.URL.Query().Get("generation")}
	if r.Method == http.MethodPost {
		if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			http.Error(w, "Logging settings require a JSON request", 415)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
		if err != nil || cmmDecodeStrictActivityJSON(raw, &req) != nil {
			http.Error(w, "Invalid or oversized logging settings request", 400)
			return
		}
		if req.Action != "save" || req.Generation == "" {
			http.Error(w, "Choose Save for the current Work Session", 400)
			return
		}
		if err = cmmValidateActivitySettings(req.Settings); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		// Missing false-valued toggles are ambiguous. Require the complete
		// settings object so partial JSON cannot silently disable diagnostics.
		if !cmmActivitySettingsFieldsPresent(raw) {
			http.Error(w, "Send complete, non-null logging settings", 400)
			return
		}
	}
	project, lease, ok := a.cmmActivityRequestIdentity(w, r, req.Project, req.Generation)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		settings, err := a.cmmLoadActivitySettings(project)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if !a.cmmActivityIdentityCurrent(project, lease, req.Generation) {
			http.Error(w, "The Work Session changed; reopen Computer Management", 409)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "project": project, "settings": settings})
		return
	}
	// The metadata-only audit may be slow; it is outside the session lock.
	if err := a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "log_settings", Result: "requested", Source: "user"}); err != nil {
		http.Error(w, "Could not record logging settings change", 500)
		return
	}
	commit, cleanup, err := a.cmmPrepareActivitySettings(project, req.Settings)
	if err != nil {
		http.Error(w, "Could not prepare logging settings", 500)
		return
	}
	defer cleanup()
	err = a.cmmCommitActivitySettings(project, lease, req.Generation, commit)
	if errors.Is(err, cmmErrActivitySettingsBusy) || errors.Is(err, cmmErrActivitySettingsChanged) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "Could not save logging settings", 500)
		return
	}
	// Storage compaction can scan several files and never holds sessionResetMu.
	cmmStorageMu.Lock()
	err = a.cmmPruneLogsLocked(project, req.Settings, 0)
	cmmStorageMu.Unlock()
	warning := ""
	if err != nil {
		warning = "Settings were saved, but older logs could not all be removed. Check the activity storage before continuing."
	}
	if auditErr := a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "log_settings", Result: "saved", Source: "user"}); auditErr != nil {
		warning = "Settings were saved, but the completion could not be written to activity history."
	}
	if !a.cmmActivityIdentityCurrent(project, lease, req.Generation) {
		http.Error(w, "The Work Session changed after settings were saved; reopen Computer Management", 409)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "project": project, "settings": req.Settings, "warning": warning})
}
