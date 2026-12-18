package main

// Phase 3: project-owned runtime policy. Every start/build/backup operation
// requires an authenticated AgentGO user and a reviewed project configuration.
import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type phase3RuntimeSettings struct {
	Reviewed      bool   `json:"reviewed"`
	BackupLimit   int    `json:"backupLimit"` // 0 means unlimited
	BuildCommand  string `json:"buildCommand"`
	TestCommand   string `json:"testCommand"`
	RunExecutable string `json:"runExecutable"` // projectwork-relative
	RunArgs       string `json:"runArgs"`
	WebPort       int    `json:"webPort"` // port used by project itself, always localhost
	ProxyEnabled  bool   `json:"proxyEnabled"`
	ProxyPort     int    `json:"proxyPort"`
	ExternalURL   string `json:"externalUrl"`
}

func defaultPhase3RuntimeSettings() phase3RuntimeSettings {
	return phase3RuntimeSettings{BackupLimit: 0, ProxyPort: 8091}
}
func validatePhase3RuntimeSettings(s phase3RuntimeSettings, httpPort, httpsPort int) error {
	switch s.BackupLimit {
	case 0, 10, 25, 50, 100, 250, 500:
	default:
		return errors.New("backup retention must be Unlimited, 500, 250, 100, 50, 25, or 10")
	}
	if len(s.BuildCommand) > 1024 || len(s.TestCommand) > 1024 || len(s.RunExecutable) > 512 || len(s.RunArgs) > 1024 || len(s.ExternalURL) > 1024 {
		return errors.New("runtime setting exceeds length limit")
	}
	if s.RunExecutable != "" {
		if _, err := safeProjectRelativePath(s.RunExecutable); err != nil {
			return fmt.Errorf("invalid run executable: %w", err)
		}
	}
	for _, v := range []string{s.BuildCommand, s.TestCommand, s.RunArgs} {
		if strings.ContainsRune(v, 0) {
			return errors.New("NUL in command")
		}
		if strings.TrimSpace(v) != "" {
			if _, err := phase3SplitArgs(v); err != nil {
				return err
			}
		}
	}
	if s.WebPort < 0 || s.WebPort > 65535 || (s.WebPort > 0 && s.WebPort < 1024) {
		return errors.New("application port must be 1024-65535 or zero")
	}
	if s.ProxyPort < 1024 || s.ProxyPort > 65535 || s.ProxyPort == httpPort || s.ProxyPort == httpsPort {
		return errors.New("proxy port must be 1024-65535 and different from AgentGO's ports")
	}
	if s.ProxyEnabled && (s.WebPort == 0 || s.WebPort == s.ProxyPort) {
		return errors.New("reverse proxy requires a distinct application port")
	}
	if s.ExternalURL != "" {
		u, e := url.Parse(s.ExternalURL)
		if e != nil || u.User != nil || !((u.Scheme == "http" || u.Scheme == "https") && u.Host != "") {
			return errors.New("external URL must be an HTTP(S) address without embedded credentials")
		}
	}
	return nil
}
func safeProjectRelativePath(value string) (string, error) {
	v := filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(value), "\\", "/"))
	if v == "" || filepath.IsAbs(v) || filepath.VolumeName(v) != "" || strings.Contains(v, ":") || strings.ContainsRune(v, 0) {
		return "", errors.New("path must be project-relative")
	}
	v = filepath.Clean(v)
	if v == "." || v == ".." || strings.HasPrefix(v, ".."+string(os.PathSeparator)) {
		return "", errors.New("path escapes project")
	}
	return v, nil
}

// Parse quoted command arguments without invoking a shell. Pipes, redirection,
// chaining and variable expansion are deliberately never interpreted.
func phase3SplitArgs(input string) ([]string, error) {
	var out []string
	var b strings.Builder
	quote := rune(0)
	open := false
	for _, ch := range input {
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				b.WriteRune(ch)
			}
			open = true
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			open = true
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			if open {
				out = append(out, b.String())
				b.Reset()
				open = false
			}
			continue
		}
		b.WriteRune(ch)
		open = true
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote in command")
	}
	if open {
		out = append(out, b.String())
	}
	if len(out) > 64 {
		return nil, errors.New("too many command arguments")
	}
	return out, nil
}
func (a *App) phase3SettingsPath(project string) (string, error) {
	dir, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agentic-runtime.json"), nil
}
func (a *App) loadPhase3Settings(project string) (phase3RuntimeSettings, error) {
	path, err := a.phase3SettingsPath(project)
	if err != nil {
		return phase3RuntimeSettings{}, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultPhase3RuntimeSettings(), nil
	}
	if err != nil {
		return phase3RuntimeSettings{}, err
	}
	s := defaultPhase3RuntimeSettings()
	if err = json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	if err = validatePhase3RuntimeSettings(s, a.cfg.HTTPPort, a.cfg.HTTPSPort); err != nil {
		return s, err
	}
	return s, nil
}
func (a *App) savePhase3Settings(project string, s phase3RuntimeSettings) error {
	if err := validatePhase3RuntimeSettings(s, a.cfg.HTTPPort, a.cfg.HTTPSPort); err != nil {
		return err
	}
	path, err := a.phase3SettingsPath(project)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(b, '\n'), 0600)
}
func (a *App) handlePhase3Settings(w http.ResponseWriter, r *http.Request) {
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, err := a.requireActiveProject()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s, e := a.loadPhase3Settings(project)
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, s)
	case http.MethodPost:
		var s phase3RuntimeSettings
		if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&s); e != nil {
			http.Error(w, "invalid settings", 400)
			return
		}
		// Only the user explicitly saving this screen can complete first-entry setup.
		if !s.Reviewed {
			http.Error(w, "review project settings before entering Agentic Mode", 400)
			return
		}
		if a.phase3ProjectRunning(project) {
			http.Error(w, "stop the managed project before changing its runtime settings", 409)
			return
		}
		if e := a.savePhase3Settings(project, s); e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		writeJSON(w, 200, s)
	default:
		http.Error(w, "method not allowed", 405)
	}
}
