package main

// Host-file history is separate from staged ProjectWork history. It survives a
// Work Session reset. Audit rotation never touches permissions or backups.
import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	cmmAuditRetentionDays       = 30
	cmmAuditMaxBytes      int64 = 50 << 20
	cmmAuditSegmentBytes  int64 = 5 << 20
	cmmBackupMaxBytes     int64 = 256 << 20
	cmmBackupMaxFiles           = 1024
)

var cmmStorageMu sync.Mutex

type cmmFileAuditEvent struct {
	Timestamp       string                     `json:"timestamp"`
	OperationID     string                     `json:"operationId,omitempty"`
	Action          string                     `json:"action"`
	FolderID        string                     `json:"folderId,omitempty"`
	FolderPath      string                     `json:"folderPath,omitempty"`
	Path            string                     `json:"path,omitempty"`
	Result          string                     `json:"result"`
	ErrorCode       string                     `json:"errorCode,omitempty"`
	BackupID        string                     `json:"backupId,omitempty"`
	Source          string                     `json:"source,omitempty"`
	Bytes           int64                      `json:"bytes,omitempty"`
	Command         *computerManagementCommand `json:"command,omitempty"`
	PID             int                        `json:"pid,omitempty"`
	ProcessIdentity string                     `json:"processIdentity,omitempty"`
	TimeoutMinutes  int                        `json:"timeoutMinutes,omitempty"`
	ExitCode        *int                       `json:"exitCode,omitempty"`
}

// All entries under this root are AgentGO-owned. Never derive a storage name
// from a model-supplied path. os.Root confines every subsequent open/remove.
func (a *App) cmmStorageRoot(project, section string) (*os.Root, error) {
	return a.cmmStorageRootMode(project, section, true)
}
func (a *App) cmmStorageRootMode(project, section string, create bool) (*os.Root, error) {
	if section != "activity" && section != "backups" && section != "diagnostics" && section != "settings" {
		return nil, errors.New("invalid Computer Management storage section")
	}
	base, err := a.projectSettingsDir(project)
	if err != nil {
		return nil, err
	}
	if create {
		if err = os.MkdirAll(base, 0700); err != nil {
			return nil, err
		}
	}
	if err = rejectSymlinkPath(a.cfg.WorkRoot, base); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err = root.Mkdir("computer-management", 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := root.Lstat("computer-management")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || isSymlinkMode(info.Mode()) {
		return nil, errors.New("Computer Management storage is not a private directory")
	}
	if create {
		directory, openErr := root.Open("computer-management")
		if openErr != nil {
			return nil, openErr
		}
		secureErr := cmmSecureStorageDirectory(directory)
		directory.Close()
		if secureErr != nil {
			return nil, secureErr
		}
	}
	parent, err := root.OpenRoot("computer-management")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if create {
		if err = parent.Mkdir(section, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err = parent.Lstat(section)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || isSymlinkMode(info.Mode()) {
		return nil, errors.New("Computer Management storage section is not a private directory")
	}
	if create {
		directory, openErr := parent.Open(section)
		if openErr != nil {
			return nil, openErr
		}
		secureErr := cmmSecureStorageDirectory(directory)
		directory.Close()
		if secureErr != nil {
			return nil, secureErr
		}
	}
	return parent.OpenRoot(section)
}

func cmmStorageEntries(root *os.Root) ([]os.DirEntry, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(4097)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(entries) > 4096 {
		return nil, errors.New("Computer Management storage contains too many entries")
	}
	return entries, nil
}

func (a *App) cmmRedactAudit(project string, event cmmFileAuditEvent) (cmmFileAuditEvent, error) {
	configured, err := a.loadTerminalEnvironment(project)
	if err != nil {
		return event, errors.New("could not load secret redaction settings; host-file history was not written")
	}
	a.mu.RLock()
	secrets := []string{}
	for _, model := range a.cfg.Models {
		secrets = append(secrets, workModeDiagnosticSecretValues(model)...)
	}
	a.mu.RUnlock()
	// Log only bounded metadata, never file contents, proposed contents, raw
	// provider output, or operating-system error strings containing secrets.
	clean := func(s string, max int) string {
		s = cmmRedactCommandText(s, configured.Variables, secrets)
		s = strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return ' '
			}
			return r
		}, s)
		if len(s) > max {
			s = strings.ToValidUTF8(s[:max], "") + "…"
		}
		return s
	}
	event.OperationID = clean(event.OperationID, 100)
	event.Action = clean(event.Action, 80)
	event.FolderID = clean(event.FolderID, 100)
	event.FolderPath = clean(event.FolderPath, 4096)
	event.Path = clean(event.Path, 4096)
	event.ProcessIdentity = clean(event.ProcessIdentity, 256)
	if event.Command != nil {
		command := cmmRedactCommand(*event.Command, configured.Variables, secrets)
		command.Label = clean(command.Label, 160)
		command.Action = clean(command.Action, 30)
		command.Executable = clean(command.Executable, 4096)
		command.WorkingDirectory = clean(command.WorkingDirectory, 4096)
		command.ExecutableSHA256 = clean(command.ExecutableSHA256, 64)
		cleanValues := func(values []string, limit, width int) []string {
			if len(values) > limit {
				values = values[:limit]
			}
			out := make([]string, len(values))
			for i, value := range values {
				out[i] = clean(value, width)
			}
			return out
		}
		command.Args = cleanValues(command.Args, 64, 256)
		command.ReadPaths = cleanValues(command.ReadPaths, 16, 512)
		command.WritePaths = cleanValues(command.WritePaths, 16, 512)
		if len(command.Network) > cmmMaxNetworkIntents {
			command.Network = command.Network[:cmmMaxNetworkIntents]
		}
		for i := range command.Network {
			command.Network[i].Mode = clean(command.Network[i].Mode, 20)
			command.Network[i].Protocol = clean(command.Network[i].Protocol, 20)
			command.Network[i].Host = clean(command.Network[i].Host, 512)
		}
		event.Command = &command
	}
	event.Result = clean(event.Result, 160)
	event.ErrorCode = clean(event.ErrorCode, 160)
	event.BackupID = clean(event.BackupID, 100)
	event.Source = clean(event.Source, 40)
	event.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	return event, nil
}

type cmmStoredSegment struct {
	name     string
	size     int64
	modified time.Time
}

// Segment age is its oldest record, not its ever-refreshed filesystem mtime.
// Daily rollover prevents an actively appended segment from retaining old data.
func cmmAuditSegmentTime(root *os.Root, name string, fallback time.Time) (time.Time, error) {
	f, err := root.Open(name)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, 64<<10))
	scanner.Buffer(make([]byte, 4096), 64<<10)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return time.Time{}, err
		}
		return fallback, nil
	}
	var event cmmFileAuditEvent
	if json.Unmarshal(scanner.Bytes(), &event) != nil {
		return time.Time{}, errors.New("host-file activity history is invalid")
	}
	created, err := time.Parse(time.RFC3339Nano, event.Timestamp)
	if err != nil {
		return time.Time{}, errors.New("host-file activity timestamp is invalid")
	}
	return created, nil
}

func cmmAuditSegments(root *os.Root) ([]cmmStoredSegment, error) {
	entries, err := cmmStorageEntries(root)
	if err != nil {
		return nil, err
	}
	out := []cmmStoredSegment{}
	for _, entry := range entries {
		if entry.Name() != "current.jsonl" && !(strings.HasPrefix(entry.Name(), "audit-") && strings.HasSuffix(entry.Name(), ".jsonl")) {
			continue
		}
		info, err := root.Lstat(entry.Name())
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("invalid activity segment")
		}
		created, err := cmmAuditSegmentTime(root, entry.Name(), info.ModTime())
		if err != nil {
			return nil, err
		}
		out = append(out, cmmStoredSegment{entry.Name(), info.Size(), created})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].modified.Equal(out[j].modified) {
			return out[i].name < out[j].name
		}
		return out[i].modified.Before(out[j].modified)
	})
	return out, nil
}

func cmmRotateAudit(root *os.Root, incoming, maxTotal int64, cutoff time.Time) error {
	segments, err := cmmAuditSegments(root)
	if err != nil {
		return err
	}
	total := incoming
	kept := []cmmStoredSegment{}
	for _, segment := range segments {
		if segment.modified.Before(cutoff) {
			if err = root.Remove(segment.name); err != nil {
				return err
			}
			continue
		}
		total += segment.size
		kept = append(kept, segment)
	}
	for _, segment := range kept {
		if total <= maxTotal {
			break
		}
		if err = root.Remove(segment.name); err != nil {
			return err
		}
		total -= segment.size
	}
	if total > maxTotal {
		return errors.New("activity record exceeds storage limit")
	}
	return nil
}

func (a *App) cmmRecordFileAudit(project string, event cmmFileAuditEvent) error {
	event, err := a.cmmRedactAudit(project, event)
	if err != nil {
		return err
	}
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if len(b) > 60<<10 {
		return errors.New("Computer Management activity metadata exceeds its 60 KiB record limit")
	}
	cmmStorageMu.Lock()
	defer cmmStorageMu.Unlock()
	settings, err := a.cmmLoadActivitySettings(project)
	if err != nil {
		return err
	}
	return a.cmmAppendLogLocked(project, "activity", append(b, '\n'), settings)
}

func (a *App) cmmReadFileAudit(project string, limit int) ([]cmmFileAuditEvent, error) {
	if limit < 1 || limit > 100 {
		limit = 100
	}
	page, err := a.cmmReadActivity(project, cmmActivityQuery{Kind: "activity", Limit: limit})
	if err != nil {
		return nil, err
	}
	entries := make([]cmmFileAuditEvent, 0, len(page.Entries))
	for _, raw := range page.Entries {
		var event cmmFileAuditEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		entries = append(entries, event)
	}
	return entries, nil
}

// Backups are exact bytes, private to this project. They are not log segments
// and are never silently rotated. At quota, fail before changing a host file.
func (a *App) cmmBackupHostFile(project, relativeLabel string, contents []byte) (string, error) {
	if len(contents) > 1<<20 {
		return "", errors.New("host-file backup exceeds the 1 MiB text-file limit")
	}
	cmmStorageMu.Lock()
	defer cmmStorageMu.Unlock()
	root, err := a.cmmStorageRoot(project, "backups")
	if err != nil {
		return "", errors.New("could not open the host-file backup directory")
	}
	defer root.Close()
	entries, err := cmmStorageEntries(root)
	if err != nil {
		return "", err
	}
	total := int64(len(contents))
	count := 0
	for _, entry := range entries {
		info, err := root.Lstat(entry.Name())
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("invalid entry in host-file backups")
		}
		total += info.Size()
		if strings.HasSuffix(entry.Name(), ".bak") {
			count++
		}
	}
	if total+(8<<10) > cmmBackupMaxBytes || count >= cmmBackupMaxFiles {
		return "", errors.New("host-file backup storage is full; archive older backups before replacing another file")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return "", err
	}
	id = "backup-" + time.Now().UTC().Format("20060102T150405") + "-" + id
	f, err := root.OpenFile(id+".bak", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(contents)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = root.Remove(id + ".bak")
		return "", errors.New("could not preserve the original host file")
	}
	hash := sha256.Sum256(contents)
	event, redactErr := a.cmmRedactAudit(project, cmmFileAuditEvent{Path: relativeLabel})
	if redactErr != nil {
		_ = root.Remove(id + ".bak")
		return "", redactErr
	}
	meta, _ := json.MarshalIndent(map[string]any{"id": id, "path": event.Path, "createdAt": event.Timestamp, "bytes": len(contents), "sha256": hex.EncodeToString(hash[:])}, "", "  ")
	f, err = root.OpenFile(id+".json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		_ = root.Remove(id + ".bak")
		return "", err
	}
	_, err = f.Write(append(meta, '\n'))
	if err == nil {
		err = f.Sync()
	}
	closeErr = f.Close()
	if err != nil || closeErr != nil {
		_ = root.Remove(id + ".json")
		_ = root.Remove(id + ".bak")
		return "", errors.New("could not preserve host-file backup metadata")
	}
	return id, nil
}
