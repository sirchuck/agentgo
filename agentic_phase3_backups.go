package main

// Project snapshots are stored outside projectwork and contain no AgentGO
// credentials or runtime database. Restore is staged and never follows links.
import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type phase3BackupEntry struct {
	Name           string `json:"name"`
	Size           int64  `json:"size"`
	Created        string `json:"created"`
	ProjectVersion string `json:"projectVersion,omitempty"`
	TestStatus     string `json:"testStatus,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

func (a *App) phase3BackupDir(project string) (string, error) {
	d, e := a.projectSettingsDir(project)
	if e != nil {
		return "", e
	}
	return filepath.Join(d, "backups"), nil
}
func phase3BackupExcluded(rel string, isDir bool) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts {
		l := strings.ToLower(p)
		if l == ".git" || l == "node_modules" || l == ".venv" || l == "__pycache__" || l == "backups" || l == ".agentgo" || l == ".env" || strings.HasPrefix(l, ".env.") || l == "credentials.json" || l == "secrets.json" || l == "config.json" || l == "models.json" || strings.HasSuffix(l, ".pem") || strings.HasSuffix(l, ".key") {
			return true
		}
	}
	return false
}
func (a *App) phase3ListBackups(project string) ([]phase3BackupEntry, error) {
	d, e := a.phase3BackupDir(project)
	if e != nil {
		return nil, e
	}
	items, e := os.ReadDir(d)
	if errors.Is(e, os.ErrNotExist) {
		return []phase3BackupEntry{}, nil
	}
	if e != nil {
		return nil, e
	}
	list := make([]phase3BackupEntry, 0, len(items))
	for _, it := range items {
		if it.IsDir() || !strings.HasPrefix(it.Name(), "snapshot-") || !strings.HasSuffix(it.Name(), ".zip") {
			continue
		}
		info, ee := it.Info()
		if ee != nil {
			continue
		}
		record := phase3BackupEntry{Name: it.Name(), Size: info.Size(), Created: info.ModTime().UTC().Format(time.RFC3339)}
		if b, e := os.ReadFile(filepath.Join(d, it.Name()+".json")); e == nil {
			var meta phase3BackupEntry
			if json.Unmarshal(b, &meta) == nil {
				record.ProjectVersion = meta.ProjectVersion
				record.TestStatus = meta.TestStatus
				record.Reason = meta.Reason
			}
		}
		list = append(list, record)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name > list[j].Name })
	return list, nil
}
func (a *App) phase3CreateBackup(project, reason string) (phase3BackupEntry, error) {
	source, e := a.projectWorkRoot(project)
	if e != nil {
		return phase3BackupEntry{}, e
	}
	dir, e := a.phase3BackupDir(project)
	if e != nil {
		return phase3BackupEntry{}, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return phase3BackupEntry{}, e
	}
	name := "snapshot-" + time.Now().UTC().Format("20060102T150405.000000000Z") + ".zip"
	tmp, e := os.CreateTemp(dir, ".backup-*.tmp")
	if e != nil {
		return phase3BackupEntry{}, e
	}
	defer os.Remove(tmp.Name())
	zw := zip.NewWriter(tmp)
	count := 0
	var total int64
	e = filepath.WalkDir(source, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == source {
			return nil
		}
		rel, er := filepath.Rel(source, path)
		if er != nil {
			return er
		}
		if phase3BackupExcluded(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("snapshot refused symbolic link: %s", rel)
		}
		if d.IsDir() {
			return nil
		}
		info, er := d.Info()
		if er != nil {
			return er
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported project file: %s", rel)
		}
		count++
		total += info.Size()
		if count > 200000 || total > (8<<30) {
			return errors.New("project snapshot exceeds safety limits")
		}
		f, er := os.Open(path)
		if er != nil {
			return er
		}
		defer f.Close()
		h, er := zip.FileInfoHeader(info)
		if er != nil {
			return er
		}
		h.Name = filepath.ToSlash(rel)
		h.Method = zip.Deflate
		w, er := zw.CreateHeader(h)
		if er != nil {
			return er
		}
		_, er = io.Copy(w, f)
		return er
	})
	if closeErr := zw.Close(); e == nil {
		e = closeErr
	}
	if syncErr := tmp.Sync(); e == nil {
		e = syncErr
	}
	if closeErr := tmp.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return phase3BackupEntry{}, e
	}
	dest := filepath.Join(dir, name)
	if e = os.Rename(tmp.Name(), dest); e != nil {
		return phase3BackupEntry{}, e
	}
	info, _ := os.Stat(dest)
	record := phase3BackupEntry{Name: name, Size: info.Size(), Created: info.ModTime().UTC().Format(time.RFC3339), Reason: reason, TestStatus: "not_run"}
	if b, e := os.ReadFile(filepath.Join(source, "version.json")); e == nil && len(b) < 8192 {
		var v map[string]any
		if json.Unmarshal(b, &v) == nil {
			for _, key := range []string{"revision", "version"} {
				if v[key] != nil {
					value := fmt.Sprint(v[key])
					if len(value) < 100 {
						record.ProjectVersion = value
					}
					break
				}
			}
		}
	}
	if b, e := os.ReadFile(filepath.Join(filepath.Dir(dir), "runtime-test-status.json")); e == nil {
		var v struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(b, &v) == nil && v.Status != "" {
			record.TestStatus = v.Status
		}
	}
	if b, e := json.MarshalIndent(record, "", "  "); e == nil {
		_ = atomicWriteFile(dest+".json", append(b, '\n'), 0600)
	}
	s, e := a.loadPhase3Settings(project)
	if e == nil && s.BackupLimit > 0 {
		entries, _ := a.phase3ListBackups(project)
		for i := s.BackupLimit; i < len(entries); i++ {
			_ = os.Remove(filepath.Join(dir, entries[i].Name))
			_ = os.Remove(filepath.Join(dir, entries[i].Name+".json"))
		}
	}
	_ = a.appendProjectActivity(project, projectActivityEntry{Kind: "runtime_backup", Status: "completed", Detail: "Saved project snapshot (" + reason + ")"})
	return record, nil
}
func (a *App) phase3ValidateBackup(project, name string) (string, error) {
	if filepath.Base(name) != name || !strings.HasPrefix(name, "snapshot-") || !strings.HasSuffix(name, ".zip") || strings.ContainsAny(name, "/\\:") {
		return "", errors.New("invalid backup name")
	}
	dir, e := a.phase3BackupDir(project)
	if e != nil {
		return "", e
	}
	p, e := safeJoin(dir, name)
	if e != nil {
		return "", e
	}
	info, e := os.Lstat(p)
	if e != nil {
		return "", e
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("backup must be a regular file")
	}
	return p, nil
}
func phase3ExtractSnapshot(path, staging string) error {
	r, e := zip.OpenReader(path)
	if e != nil {
		return e
	}
	defer r.Close()
	if len(r.File) > 200000 {
		return errors.New("too many snapshot entries")
	}
	var total uint64
	seen := map[string]bool{}
	for _, f := range r.File {
		name := f.Name
		if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
			return errors.New("unsafe backup entry")
		}
		clean := filepath.Clean(filepath.FromSlash(name))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) || seen[clean] {
			return errors.New("unsafe or duplicate backup entry")
		}
		seen[clean] = true
		if f.Mode()&os.ModeSymlink != 0 || (!f.Mode().IsRegular() && !f.FileInfo().IsDir()) {
			return errors.New("unsafe backup file mode")
		}
		total += f.UncompressedSize64
		if total > 8<<30 {
			return errors.New("snapshot exceeds unpack limit")
		}
		if phase3BackupExcluded(clean, f.FileInfo().IsDir()) {
			return errors.New("snapshot contains excluded sensitive path")
		}
		dest, e := safeJoin(staging, clean)
		if e != nil {
			return e
		}
		if f.FileInfo().IsDir() {
			if e = os.MkdirAll(dest, 0755); e != nil {
				return e
			}
			continue
		}
		if e = os.MkdirAll(filepath.Dir(dest), 0755); e != nil {
			return e
		}
		in, e := f.Open()
		if e != nil {
			return e
		}
		out, e := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.Mode().Perm()&0777)
		if e != nil {
			in.Close()
			return e
		}
		_, e = io.CopyN(out, in, int64(f.UncompressedSize64))
		outErr := out.Close()
		inErr := in.Close()
		if e != nil {
			return e
		}
		if outErr != nil {
			return outErr
		}
		if inErr != nil {
			return inErr
		}
	}
	return nil
}
func phase3PreserveExcluded(source, staging string) error {
	return filepath.WalkDir(source, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == source {
			return nil
		}
		rel, e := filepath.Rel(source, p)
		if e != nil {
			return e
		}
		if !phase3BackupExcluded(rel, d.IsDir()) {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("cannot preserve symlink in excluded data")
		}
		if d.IsDir() {
			err = filepath.WalkDir(p, func(child string, c os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				r, e := filepath.Rel(source, child)
				if e != nil {
					return e
				}
				dest, e := safeJoin(staging, r)
				if e != nil {
					return e
				}
				if c.Type()&os.ModeSymlink != 0 {
					return fmt.Errorf("excluded directory contains symlink: %s", r)
				}
				if c.IsDir() {
					return os.MkdirAll(dest, 0700)
				}
				if !c.Type().IsRegular() {
					return errors.New("unsupported excluded data")
				}
				if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
					return e
				}
				in, e := os.Open(child)
				if e != nil {
					return e
				}
				defer in.Close()
				out, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if e != nil {
					return e
				}
				_, e = io.Copy(out, in)
				ce := out.Close()
				if e != nil {
					return e
				}
				return ce
			})
			if err != nil {
				return err
			}
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return errors.New("unsupported excluded file")
		}
		dest, e := safeJoin(staging, rel)
		if e != nil {
			return e
		}
		if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
			return e
		}
		in, e := os.Open(p)
		if e != nil {
			return e
		}
		defer in.Close()
		out, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, in)
		ce := out.Close()
		if e != nil {
			return e
		}
		return ce
	})
}
func (a *App) phase3RestoreBackup(project, name string) error {
	if a.phase3ProjectRunning(project) {
		return errors.New("stop the project before restoring")
	}
	s := a.persistentAgenticSnapshot()
	if s.Project == project && persistentAgenticActive(s.Status) {
		return errors.New("stop the active Agentic task before restoring")
	}
	path, e := a.phase3ValidateBackup(project, name)
	if e != nil {
		return e
	}
	root, e := a.projectWorkRoot(project)
	if e != nil {
		return e
	}
	dir, e := a.projectSettingsDir(project)
	if e != nil {
		return e
	}
	stage, e := os.MkdirTemp(dir, ".restore-stage-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	if e = phase3ExtractSnapshot(path, stage); e != nil {
		return e
	}
	if e = phase3PreserveExcluded(root, stage); e != nil {
		return e
	}
	if _, e = a.phase3CreateBackup(project, "before restore"); e != nil {
		return fmt.Errorf("could not preserve current files: %w", e)
	}
	old := filepath.Join(dir, ".restore-previous-"+time.Now().UTC().Format("20060102150405.000000000"))
	if e = os.Rename(root, old); e != nil {
		return e
	}
	if e = os.Rename(stage, root); e != nil {
		_ = os.Rename(old, root)
		return fmt.Errorf("restore failed; previous project retained: %w", e)
	}
	_ = os.RemoveAll(old)
	_ = a.appendProjectActivity(project, projectActivityEntry{Kind: "runtime_restore", Status: "completed", Detail: "Restored snapshot " + name})
	return nil
}
func (a *App) handlePhase3Backups(w http.ResponseWriter, r *http.Request) {
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, e := a.requireActiveProject()
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	if r.Method == http.MethodGet {
		if r.URL.Query().Get("download") != "" {
			p, e := a.phase3ValidateBackup(project, r.URL.Query().Get("download"))
			if e != nil {
				http.Error(w, e.Error(), 400)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", "attachment; filename=\""+filepath.Base(p)+"\"")
			http.ServeFile(w, r, p)
			return
		}
		list, e := a.phase3ListBackups(project)
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		writeJSON(w, 200, map[string]any{"backups": list})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Action string `json:"action"`
		Name   string `json:"name"`
	}
	if e = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); e != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	a.phase3OperationMu.Lock()
	defer a.phase3OperationMu.Unlock()
	switch req.Action {
	case "create":
		v, e := a.phase3CreateBackup(project, "manual")
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		writeJSON(w, 200, v)
	case "delete":
		p, e := a.phase3ValidateBackup(project, req.Name)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		if e = os.Remove(p); e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		_ = os.Remove(p + ".json")
		writeJSON(w, 200, map[string]any{"ok": true})
	case "restore":
		if e = a.phase3RestoreBackup(project, req.Name); e != nil {
			http.Error(w, e.Error(), 409)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		http.Error(w, "unknown backup action", 400)
	}
}
