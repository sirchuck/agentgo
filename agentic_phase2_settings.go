package main

// Phase 2: per-project Agentic tools and local Observer policy. All tool calls
// must be authorized by this server-side policy; AI prose never grants access.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type agenticPhase2Settings struct {
	ReadSource                   bool     `json:"readSource"`
	WriteNotes                   bool     `json:"writeNotes"`
	RunPrograms                  bool     `json:"runPrograms"`
	DesktopVision                bool     `json:"desktopVision"`
	DesktopControl               bool     `json:"desktopControl"`
	ObserverSafetyPause          bool     `json:"observerSafetyPause"`
	DesktopTimeoutMinutes        int      `json:"desktopTimeoutMinutes"`
	DesktopVisionVerifiedModelID string   `json:"desktopVisionVerifiedModelId,omitempty"`
	BrowserRead                  bool     `json:"browserRead"`
	BrowserInteract              bool     `json:"browserInteract"`
	LocalNetwork                 bool     `json:"localNetwork"`
	ApprovedHosts                []string `json:"approvedHosts"`
	ContextMode                  string   `json:"contextMode"` // automatic, 16k, 64k, manual
	ManualContext                int      `json:"manualContext"`
	Verified16K                  bool     `json:"verified16k"`
	Verified32K                  bool     `json:"verified32k"`
	Verified64K                  bool     `json:"verified64k"`
	VerifiedModelID              string   `json:"verifiedModelId,omitempty"`
	MaxActions                   int      `json:"maxActions"`
}

func defaultAgenticPhase2Settings() agenticPhase2Settings {
	return agenticPhase2Settings{
		ReadSource: true, WriteNotes: true, RunPrograms: true,
		DesktopVision: true, DesktopControl: false, ObserverSafetyPause: true, DesktopTimeoutMinutes: 30, BrowserRead: true,
		BrowserInteract: false, LocalNetwork: false,
		ApprovedHosts: []string{}, ContextMode: "automatic", ManualContext: 32768, MaxActions: 1000,
	}
}

func normalizeAgenticPhase2Settings(s agenticPhase2Settings) (agenticPhase2Settings, error) {
	if s.DesktopTimeoutMinutes < 1 || s.DesktopTimeoutMinutes > 180 {
		return s, errors.New("desktop action timeout must be between 1 and 180 minutes")
	}
	s.ReadSource = true // Observer needs read-only access to selected source.
	s.WriteNotes = true // Notes are confined to AgentGO's private settings tree.
	switch s.ContextMode {
	case "automatic", "16k", "64k", "manual":
	default:
		return s, errors.New("context mode must be automatic, 16k, 64k or manual")
	}
	if s.ContextMode == "64k" && !s.Verified64K {
		return s, errors.New("64K option requires successful calibration; use Manual to override")
	}
	if s.ManualContext < 4096 || s.ManualContext > 262144 {
		return s, errors.New("manual context must be between 4K and 256K")
	}
	if s.MaxActions < 1 || s.MaxActions > 50000 {
		return s, errors.New("max Observer actions must be between 1 and 50000")
	}
	seen := map[string]bool{}
	hosts := make([]string, 0, len(s.ApprovedHosts))
	if len(s.ApprovedHosts) > 32 {
		return s, errors.New("maximum 32 approved hosts")
	}
	for _, h := range s.ApprovedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if strings.ContainsAny(h, "/@?#\\ ") || strings.Contains(h, "..") || strings.HasPrefix(h, ".") || len(h) > 253 {
			return s, fmt.Errorf("invalid approved host %q", h)
		}
		if h == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(h); err == nil {
			return s, errors.New("approved hosts must be hostnames without ports")
		}
		if !seen[h] {
			hosts = append(hosts, h)
			seen[h] = true
		}
	}
	sort.Strings(hosts)
	s.ApprovedHosts = hosts
	return s, nil
}

func (a *App) agenticPhase2Path(project string) (string, error) {
	d, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(d, "agentic-tools.json")
}
func (a *App) loadAgenticPhase2Settings(project string) (agenticPhase2Settings, error) {
	path, err := a.agenticPhase2Path(project)
	if err != nil {
		return agenticPhase2Settings{}, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultAgenticPhase2Settings(), nil
	}
	if err != nil {
		return agenticPhase2Settings{}, err
	}
	s := defaultAgenticPhase2Settings()
	if err = json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	return normalizeAgenticPhase2Settings(s)
}
func (a *App) saveAgenticPhase2Settings(project string, s agenticPhase2Settings) error {
	s, err := normalizeAgenticPhase2Settings(s)
	if err != nil {
		return err
	}
	p, err := a.agenticPhase2Path(project)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(p, append(b, '\n'), 0600)
}
func (a *App) handleAgenticPhase2Settings(w http.ResponseWriter, r *http.Request) {
	project, err := a.requireActiveProject()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s, err := a.phase2CalibrationAvailability(project)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, s)
	case http.MethodPost:
		if !a.requireActiveSessionMatch(w, r) {
			return
		}
		old, err := a.phase2CalibrationAvailability(project)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		var update struct {
			ReadSource            *bool     `json:"readSource"`
			WriteNotes            *bool     `json:"writeNotes"`
			RunPrograms           *bool     `json:"runPrograms"`
			DesktopVision         *bool     `json:"desktopVision"`
			DesktopControl        *bool     `json:"desktopControl"`
			ObserverSafetyPause   *bool     `json:"observerSafetyPause"`
			DesktopTimeoutMinutes *int      `json:"desktopTimeoutMinutes"`
			BrowserRead           *bool     `json:"browserRead"`
			BrowserInteract       *bool     `json:"browserInteract"`
			LocalNetwork          *bool     `json:"localNetwork"`
			ApprovedHosts         *[]string `json:"approvedHosts"`
			ContextMode           *string   `json:"contextMode"`
			ManualContext         *int      `json:"manualContext"`
			MaxActions            *int      `json:"maxActions"`
		}
		if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&update); err != nil {
			http.Error(w, "invalid settings", 400)
			return
		}
		if update.ReadSource != nil && !*update.ReadSource {
			http.Error(w, "source inspection is required and read-only", 400)
			return
		}
		if update.WriteNotes != nil && !*update.WriteNotes {
			http.Error(w, "Observer notes are always available", 400)
			return
		}
		if update.RunPrograms != nil {
			old.RunPrograms = *update.RunPrograms
		}
		if update.DesktopVision != nil {
			old.DesktopVision = *update.DesktopVision
		}
		if update.ObserverSafetyPause != nil {
			old.ObserverSafetyPause = *update.ObserverSafetyPause
		}
		if update.DesktopTimeoutMinutes != nil {
			old.DesktopTimeoutMinutes = *update.DesktopTimeoutMinutes
		}
		if update.DesktopControl != nil {
			if *update.DesktopControl {
				selected, selErr := a.loadPhase4Settings(project)
				if selErr != nil {
					http.Error(w, "Cannot verify selected Observer", 500)
					return
				}
				if !old.DesktopControl || old.DesktopVisionVerifiedModelID == "" || old.DesktopVisionVerifiedModelID != selected.ObserverModelID {
					verifyCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
					modelID, verifyErr := a.phase7VerifyObserverVision(verifyCtx, project)
					cancel()
					if verifyErr != nil {
						http.Error(w, "Desktop Control not enabled: "+verifyErr.Error(), 400)
						return
					}
					old.DesktopVisionVerifiedModelID = modelID
				}
			} else {
				old.DesktopVisionVerifiedModelID = ""
				// Disabling desktop control immediately cancels any running
				// sequence; a current input may finish but no next action runs.
				a.phase7EmergencyStop(project)
			}
			old.DesktopControl = *update.DesktopControl
		}
		if update.BrowserRead != nil {
			old.BrowserRead = *update.BrowserRead
		}
		if update.BrowserInteract != nil {
			old.BrowserInteract = *update.BrowserInteract
		}
		if update.LocalNetwork != nil {
			old.LocalNetwork = *update.LocalNetwork
		}
		if update.ApprovedHosts != nil {
			old.ApprovedHosts = *update.ApprovedHosts
		}
		if update.ContextMode != nil {
			old.ContextMode = *update.ContextMode
		}
		if update.ManualContext != nil {
			old.ManualContext = *update.ManualContext
		}
		if update.MaxActions != nil {
			old.MaxActions = *update.MaxActions
		}
		// Verified64K belongs only to the calibration routine, not the browser.
		if err = a.saveAgenticPhase2Settings(project, old); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		s, _ := a.loadAgenticPhase2Settings(project)
		writeJSON(w, 200, s)
	default:
		http.Error(w, "method not allowed", 405)
	}
}
func (a *App) phase2RequireActiveTask(project string) error {
	s := a.persistentAgenticSnapshot()
	if s.Project != project || !persistentAgenticActive(s.Status) {
		return errors.New("Agentic tool requires an active project Agentic session")
	}
	if s.Status == "stopped" || s.Status == "completed" {
		return errors.New("Agentic task is no longer active")
	}
	return nil
}
func agenticPhase2ContextLength(s agenticPhase2Settings) int {
	switch s.ContextMode {
	case "16k":
		return 16384
	case "64k":
		if s.Verified64K {
			return 65536
		}
		return 32768
	case "manual":
		return s.ManualContext
	default:
		if s.Verified32K {
			return 32768
		}
		// The first run never silently starts a large unverified context.
		// User can opt in to calibration or choose Manual explicitly.
		return 16384
	}
}
func parsePhase2ContextValue(v string) (int, error) {
	v = strings.TrimSpace(strings.ToLower(v))
	v = strings.TrimSuffix(v, "k")
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, err
	}
	if n > 0 && n < 1000 {
		n *= 1024
	}
	if n < 4096 || n > 262144 {
		return 0, errors.New("context outside allowed bounds")
	}
	return n, nil
}
