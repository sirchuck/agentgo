package main

// A1-012: user-initiated, checksum-verified AgentGO updates. No automatic
// background check or unattended installation. The same executable's helper
// mode applies a validated, staged release only after the server has exited.
import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const agentGOUpdateManifestURL = "https://agentgo.frostcandy.com/update.json"
const agentGOUpdateHost = "agentgo.frostcandy.com"
const agentGOUpdateMaxZip = int64(750 << 20)

var agentGOUpdateClient = &http.Client{
	Timeout: 30 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.Host != agentGOUpdateHost || len(via) > 3 {
			return errors.New("redirect outside authorized update host")
		}
		return nil
	},
}

// Distributions can be large. Only the user-triggered ZIP download uses this
// longer bounded client; checking the manifest remains quick.
var agentGOUpdateDownloadClient = &http.Client{
	Timeout:       10 * time.Minute,
	CheckRedirect: agentGOUpdateClient.CheckRedirect,
}

type agentGOUpdateManifest struct {
	Revision     int    `json:"revision"`
	ReleaseTitle string `json:"release_title"`
	ZipURL       string `json:"zip_url"`
	SHA256       string `json:"sha256"`
}
type agentGOUpdateStagedFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}
type agentGOUpdateInstallPlan struct {
	Revision int                       `json:"revision"`
	Files    []agentGOUpdateStagedFile `json:"files"`
}

func (a *App) currentRevisionNumber() int {
	n, _ := strconv.Atoi(normalizeRevisionLabel(a.release.Revision))
	return n
}
func validateAgentGOUpdateManifest(m agentGOUpdateManifest) error {
	if m.Revision < 1 || m.Revision > 9999999 {
		return errors.New("invalid update revision")
	}
	if m.ZipURL != "https://agentgo.frostcandy.com/AgentGO.zip" {
		return errors.New("update ZIP URL is not the authorized AgentGO distribution")
	}
	if len(m.SHA256) != 64 {
		return errors.New("invalid update checksum")
	}
	if _, err := hex.DecodeString(m.SHA256); err != nil {
		return fmt.Errorf("invalid update checksum: %w", err)
	}
	if len(m.ReleaseTitle) > 180 {
		return errors.New("invalid release title")
	}
	return nil
}
func fetchAgentGOUpdateManifest(ctx context.Context) (agentGOUpdateManifest, error) {
	var m agentGOUpdateManifest
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, agentGOUpdateManifestURL, nil)
	if err != nil {
		return m, err
	}
	req.Header.Set("Accept", "application/json")
	response, err := agentGOUpdateClient.Do(req)
	if err != nil {
		return m, fmt.Errorf("could not reach AgentGO update server: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return m, fmt.Errorf("update manifest returned HTTP %d", response.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&m); err != nil {
		return m, fmt.Errorf("invalid update manifest: %w", err)
	}
	if err = validateAgentGOUpdateManifest(m); err != nil {
		return m, err
	}
	return m, nil
}
func (a *App) handleAgentGOUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	m, err := fetchAgentGOUpdateManifest(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	writeJSON(w, 200, map[string]any{"revision": m.Revision, "release_title": m.ReleaseTitle, "available": m.Revision > a.currentRevisionNumber(), "current_revision": a.currentRevisionNumber()})
}
func downloadAgentGOArchive(ctx context.Context, m agentGOUpdateManifest, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.ZipURL, nil)
	if err != nil {
		return err
	}
	response, err := agentGOUpdateDownloadClient.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("update download returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > agentGOUpdateMaxZip {
		return errors.New("update ZIP exceeds size limit")
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(response.Body, agentGOUpdateMaxZip+1))
	if err != nil {
		return err
	}
	if n > agentGOUpdateMaxZip {
		return errors.New("update ZIP exceeds size limit")
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), m.SHA256) {
		return errors.New("update checksum mismatch: installation not allowed")
	}
	return f.Sync()
}

// Download is read-only; the browser saves the verified original ZIP.
func (a *App) handleAgentGOUpdateDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	m, err := fetchAgentGOUpdateManifest(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	tmp, err := os.MkdirTemp("", "agentgo-manual-update-*")
	if err != nil {
		http.Error(w, "download staging unavailable", 500)
		return
	}
	defer os.RemoveAll(tmp)
	destination := filepath.Join(tmp, "AgentGO.zip")
	if err = downloadAgentGOArchive(r.Context(), m, destination); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=AgentGO-r%d.zip", m.Revision))
	http.ServeFile(w, r, destination)
}
func updateArchivePath(name string) (string, error) {
	if name == "" || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return "", errors.New("unsafe ZIP filename")
	}
	clean := filepath.ToSlash(filepath.Clean(name))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains("/"+clean, "/../") {
		return "", errors.New("unsafe ZIP traversal")
	}
	for _, prefix := range []string{"agentgo/", "dist/"} {
		if strings.HasPrefix(strings.ToLower(clean), prefix) {
			clean = clean[len(prefix):]
		}
	}
	if strings.HasPrefix(strings.ToLower(clean), "dist/") {
		clean = clean[5:]
	}
	if clean == "" || strings.EqualFold(clean, "agentgo") {
		return "", nil
	}
	return clean, nil
}
func updateArchiveInstallable(rel string) bool {
	lower := strings.ToLower(rel)
	if lower == "version.json" || lower == "model_names.json" || lower == "config.example.json" || lower == "models.example.json" || lower == "go.mod" || lower == "go.sum" {
		return true
	}
	if !strings.Contains(rel, "/") {
		return strings.HasSuffix(lower, ".go") && !strings.HasSuffix(lower, "_test.go") || strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".dll")
	}
	switch strings.Split(lower, "/")[0] {
	case "assets", "templates", "system_prompts":
		return true
	case "adapters":
		return strings.HasSuffix(lower, ".go") && !strings.HasSuffix(lower, "_test.go")
	}
	return false
}
func updateStagingLocation() (string, error) {
	return os.MkdirTemp("", "agentgo-update-stage-*")
}
func stageVerifiedAgentGOArchive(zipPath, stage string, revision int) (agentGOUpdateInstallPlan, error) {
	var plan agentGOUpdateInstallPlan
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return plan, err
	}
	defer zr.Close()
	if len(zr.File) > 7000 {
		return plan, errors.New("too many files in update archive")
	}
	plan.Revision = revision
	seen := map[string]bool{}
	var total int64
	var foundVersion bool
	for _, zf := range zr.File {
		name, err := updateArchivePath(zf.Name)
		if err != nil {
			return plan, err
		}
		if zf.FileInfo().IsDir() || name == "" {
			continue
		}
		if !zf.Mode().IsRegular() {
			return plan, errors.New("non-regular ZIP entry refused")
		}
		if !updateArchiveInstallable(name) {
			continue
		} // preserve config, projects, logs, mail, credentials, binaries cache.
		folded := strings.ToLower(name)
		if seen[folded] {
			return plan, errors.New("duplicate ZIP entry: " + name)
		}
		seen[folded] = true
		if zf.UncompressedSize64 > 300<<20 {
			return plan, errors.New("oversized ZIP entry")
		}
		total += int64(zf.UncompressedSize64)
		if total > 1500<<20 {
			return plan, errors.New("excessive decompressed update size")
		}
		dest := filepath.Join(stage, "payload", filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return plan, err
		}
		in, err := zf.Open()
		if err != nil {
			return plan, err
		}
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			in.Close()
			return plan, err
		}
		n, copyErr := io.Copy(out, io.LimitReader(in, int64(zf.UncompressedSize64)+1))
		closeErr := out.Close()
		in.Close()
		if copyErr != nil {
			return plan, copyErr
		}
		if closeErr != nil {
			return plan, closeErr
		}
		if n != int64(zf.UncompressedSize64) {
			return plan, errors.New("ZIP decompression size mismatch")
		}
		if folded == "version.json" {
			var vers struct {
				Revision string `json:"revision"`
			}
			b, e := os.ReadFile(dest)
			if e != nil {
				return plan, e
			}
			if e = json.Unmarshal(b, &vers); e != nil {
				return plan, e
			}
			v, _ := strconv.Atoi(normalizeRevisionLabel(vers.Revision))
			if v != revision {
				return plan, errors.New("ZIP revision does not match signed manifest metadata")
			}
			foundVersion = true
		}
		plan.Files = append(plan.Files, agentGOUpdateStagedFile{Path: name, Size: n})
	}
	if !foundVersion {
		return plan, errors.New("ZIP missing version.json")
	}
	if len(plan.Files) < 2 {
		return plan, errors.New("update ZIP contains no installable application files")
	}
	sort.Slice(plan.Files, func(i, j int) bool { return plan.Files[i].Path < plan.Files[j].Path })
	return plan, nil
}
func copyAgentGOFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err = out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
func buildAgentGOReleaseExecutable(ctx context.Context, stage, exeName string, plan *agentGOUpdateInstallPlan) error {
	for _, f := range plan.Files {
		if strings.EqualFold(f.Path, exeName) {
			return nil
		}
	}
	source := filepath.Join(stage, "payload")
	// Published distributions can name their Windows binary by platform.
	for _, f := range plan.Files {
		if strings.EqualFold(f.Path, "agentgo-windows-amd64.exe") {
			src := filepath.Join(source, filepath.FromSlash(f.Path))
			dst := filepath.Join(source, exeName)
			if strings.EqualFold(src, dst) {
				return nil
			}
			if err := copyAgentGOFile(src, dst, 0600); err != nil {
				return err
			}
			fi, err := os.Stat(dst)
			if err != nil {
				return err
			}
			plan.Files = append(plan.Files, agentGOUpdateStagedFile{Path: exeName, Size: fi.Size()})
			return nil
		}
	}
	if _, err := os.Stat(filepath.Join(source, "go.mod")); err != nil {
		return errors.New("the release ZIP has no executable or buildable Go module")
	}
	// Compile BEFORE stopping the running application. If Go is missing or
	// build fails, leave the installation untouched and report the error.
	binary := filepath.Join(source, exeName)
	cmd := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	cmd.Dir = source
	output, err := cmd.CombinedOutput()
	if err != nil {
		msg := string(output)
		if len(msg) > 1800 {
			msg = msg[len(msg)-1800:]
		}
		return fmt.Errorf("cannot build update executable (install Go or publish a Windows binary): %w: %s", err, msg)
	}
	info, err := os.Stat(binary)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("update executable was not produced")
	}
	plan.Files = append(plan.Files, agentGOUpdateStagedFile{Path: exeName, Size: info.Size()})
	return nil
}
func (a *App) handleAgentGOUpdateInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if runtime.GOOS != "windows" {
		http.Error(w, "automatic updating currently requires a Windows AgentGO host", 501)
		return
	}
	var request struct {
		Confirm bool `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil || !request.Confirm {
		http.Error(w, "explicit confirmation required", 400)
		return
	}
	a.updateMu.Lock()
	if a.updateInstalling {
		a.updateMu.Unlock()
		http.Error(w, "another update is in progress", 409)
		return
	}
	a.updateInstalling = true
	a.updateMu.Unlock()
	defer func() { a.updateMu.Lock(); a.updateInstalling = false; a.updateMu.Unlock() }()
	m, err := fetchAgentGOUpdateManifest(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	if m.Revision <= a.currentRevisionNumber() {
		http.Error(w, "no newer revision available", 409)
		return
	}
	stage, err := updateStagingLocation()
	if err != nil {
		http.Error(w, "could not create secure staging folder", 500)
		return
	}
	started := false
	defer func() {
		if !started {
			os.RemoveAll(stage)
		}
	}()
	archive := filepath.Join(stage, "AgentGO.zip")
	if err = downloadAgentGOArchive(r.Context(), m, archive); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	plan, err := stageVerifiedAgentGOArchive(archive, stage, m.Revision)
	if err != nil {
		http.Error(w, err.Error(), 422)
		return
	}
	runningExe, err := os.Executable()
	if err != nil {
		http.Error(w, "could not locate running AgentGO executable", 500)
		return
	}
	exeName := filepath.Base(runningExe)
	if !strings.HasSuffix(strings.ToLower(exeName), ".exe") {
		http.Error(w, "automatic update requires a Windows executable", 500)
		return
	}
	if err = buildAgentGOReleaseExecutable(r.Context(), stage, exeName, &plan); err != nil {
		http.Error(w, err.Error(), 422)
		return
	}
	planBytes, err := json.Marshal(plan)
	if err != nil {
		http.Error(w, "could not prepare update plan", 500)
		return
	}
	if err = os.WriteFile(filepath.Join(stage, "install-plan.json"), planBytes, 0600); err != nil {
		http.Error(w, "could not stage update plan", 500)
		return
	}
	// Run a copy of the original binary from the temporary directory. This
	// separate process can replace a Windows executable after AgentGO exits.
	helper := filepath.Join(stage, "agentgo-update-helper.exe")
	if err = copyAgentGOFile(runningExe, helper, 0700); err != nil {
		http.Error(w, "could not stage updater helper: "+err.Error(), 500)
		return
	}
	installDir := filepath.Dir(runningExe)
	cmd := exec.Command(helper, "--agentgo-apply-update", stage, installDir, strconv.Itoa(os.Getpid()), exeName)
	cmd.Dir = installDir
	if err = cmd.Start(); err != nil {
		http.Error(w, "could not start updater helper: "+err.Error(), 500)
		return
	}
	if err = cmd.Process.Release(); err != nil {
		a.logf("system", "warn", "updater helper release: %v", err)
	}
	started = true
	a.updatePersistentAgenticOnUpdate()
	writeJSON(w, 202, map[string]any{"ok": true, "message": "Verified update staged. AgentGO is shutting down for installation and restart."})
	go func() {
		time.Sleep(500 * time.Millisecond)
		select {
		case a.shutdownCh <- struct{}{}:
		default:
		}
	}()
}
func (a *App) updatePersistentAgenticOnUpdate() {
	a.persistentAgenticMu.Lock()
	defer a.persistentAgenticMu.Unlock()
	if a.persistentAgenticCancel != nil {
		a.persistentAgenticCancel()
	}
	if persistentAgenticActive(a.persistentAgenticState.Status) {
		a.persistentAgenticState.Status = "stopped"
		a.persistentAgenticState.Message = "Agentic task stopped for user-requested AgentGO update."
		a.persistentAgenticState.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		a.persistentAgenticState.Revision++
		_ = a.persistAgenticStateLocked()
	}
}

type agentGOUpdateBackedUpFile struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

func applyAgentGOUpdateFromHelper(stage, installDir, exeName string) error {
	b, err := os.ReadFile(filepath.Join(stage, "install-plan.json"))
	if err != nil {
		return err
	}
	var plan agentGOUpdateInstallPlan
	if err = json.Unmarshal(b, &plan); err != nil {
		return err
	}
	if plan.Revision < 1 || len(plan.Files) == 0 {
		return errors.New("invalid staged update plan")
	}
	backupDir := filepath.Join(installDir, "work", "update-backups", fmt.Sprintf("r%d-%d", plan.Revision, time.Now().Unix()))
	if err = os.MkdirAll(backupDir, 0700); err != nil {
		return err
	}
	applied := []agentGOUpdateBackedUpFile{}
	rollback := func(originalErr error) error {
		for i := len(applied) - 1; i >= 0; i-- {
			entry := applied[i]
			dst := filepath.Join(installDir, filepath.FromSlash(entry.Path))
			if entry.Exists {
				_ = copyAgentGOFile(filepath.Join(backupDir, filepath.FromSlash(entry.Path)), dst, 0644)
			} else {
				_ = os.Remove(dst)
			}
		}
		return fmt.Errorf("AgentGO update rolled back after installation error: %w", originalErr)
	}
	// Version last so a partially applied update is never advertised as current.
	sort.Slice(plan.Files, func(i, j int) bool {
		if plan.Files[i].Path == "version.json" {
			return false
		}
		if plan.Files[j].Path == "version.json" {
			return true
		}
		return plan.Files[i].Path < plan.Files[j].Path
	})
	for _, f := range plan.Files {
		if !updateArchiveInstallable(f.Path) || f.Path != filepath.ToSlash(filepath.Clean(f.Path)) {
			return rollback(errors.New("invalid staged path"))
		}
		src := filepath.Join(stage, "payload", filepath.FromSlash(f.Path))
		dest := filepath.Join(installDir, filepath.FromSlash(f.Path))
		info, err := os.Stat(src)
		if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
			return rollback(errors.New("missing or changed staged file"))
		}
		if err = os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return rollback(err)
		}
		old, statErr := os.Stat(dest)
		exists := statErr == nil
		if statErr != nil && !os.IsNotExist(statErr) {
			return rollback(statErr)
		}
		if exists && !old.Mode().IsRegular() {
			return rollback(errors.New("non-file update destination"))
		}
		if exists {
			bak := filepath.Join(backupDir, filepath.FromSlash(f.Path))
			if err = os.MkdirAll(filepath.Dir(bak), 0700); err != nil {
				return rollback(err)
			}
			if err = copyAgentGOFile(dest, bak, 0600); err != nil {
				return rollback(err)
			}
		}
		applied = append(applied, agentGOUpdateBackedUpFile{Path: f.Path, Exists: exists})
		temp := dest + ".agentgo-new"
		if err = copyAgentGOFile(src, temp, 0644); err != nil {
			return rollback(err)
		}
		if exists {
			if err = os.Remove(dest); err != nil {
				_ = os.Remove(temp)
				return rollback(err)
			}
		}
		if err = os.Rename(temp, dest); err != nil {
			_ = os.Remove(temp)
			return rollback(err)
		}
	}
	// Start the updated binary. A failed launch triggers rollback and restart
	// of the prior version; an app's later runtime failure cannot be inferred.
	updatedExe := filepath.Join(installDir, exeName)
	restart := exec.Command(updatedExe)
	restart.Dir = installDir
	if err = restart.Start(); err != nil {
		err = rollback(err)
		oldCmd := exec.Command(updatedExe)
		oldCmd.Dir = installDir
		_ = oldCmd.Start()
		return err
	}
	_ = restart.Process.Release()
	_ = os.RemoveAll(stage)
	return nil
}
func runAgentGOUpdateHelper(args []string) int {
	if len(args) != 4 {
		fmt.Fprintln(os.Stderr, "invalid updater arguments")
		return 2
	}
	stage, installDir, parent, exeName := args[0], args[1], args[2], args[3]
	if stage == "" || installDir == "" || filepath.Base(exeName) != exeName {
		return 2
	}
	pid, err := strconv.Atoi(parent)
	if err != nil || pid < 1 {
		return 2
	}
	if err = waitForAgentGOUpdaterParent(pid, 70*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, "Update helper: ", err)
		return 1
	}
	if err = applyAgentGOUpdateFromHelper(stage, installDir, exeName); err != nil {
		fmt.Fprintln(os.Stderr, "Update helper: ", err)
		return 1
	}
	return 0
}
