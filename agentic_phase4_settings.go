package main

// A1-006 / R-005 / R-006: per-project Agentic model, context, cost, and
// resource policy. No secrets or provider credentials are persisted here.
import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type phase4ModelRates struct {
	InputUSDPerMillion  float64 `json:"inputUSDPerMillion"`
	OutputUSDPerMillion float64 `json:"outputUSDPerMillion"`
}
type phase4ContextSetting struct {
	Mode   string `json:"mode"` // automatic / manual
	Tokens int    `json:"tokens"`
}
type phase4ObserverContext struct {
	Mode   string `json:"mode"` // automatic / 16k / 64k / manual
	Tokens int    `json:"tokens"`
}
type phase4ProjectSettings struct {
	BuilderModelID   string                           `json:"builderModelId"`
	ObserverModelID  string                           `json:"observerModelId"`
	BudgetUSD        float64                          `json:"budgetUSD"`
	ModelRates       map[string]phase4ModelRates      `json:"modelRates"`
	BuilderContexts  map[string]phase4ContextSetting  `json:"builderContexts"`
	ObserverContexts map[string]phase4ObserverContext `json:"observerContexts"`
	// Resource thresholds. The collector is separate from Monitor-AI schedules.
	MaxCPUTempC      float64 `json:"maxCpuTempC"`
	MaxMemoryPercent float64 `json:"maxMemoryPercent"`
	MaxCPUPercent    float64 `json:"maxCpuPercent"`
	CPUHighSeconds   int     `json:"cpuHighSeconds"`
}

func defaultPhase4Settings() phase4ProjectSettings {
	return phase4ProjectSettings{BudgetUSD: 20, ModelRates: map[string]phase4ModelRates{}, BuilderContexts: map[string]phase4ContextSetting{}, ObserverContexts: map[string]phase4ObserverContext{}, MaxCPUTempC: 90, MaxMemoryPercent: 94, MaxCPUPercent: 99, CPUHighSeconds: 60}
}
func (a *App) phase4SettingsPath(project string) (string, error) {
	root, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(root, "agentic-phase4.json")
}
func (a *App) loadPhase4Settings(project string) (phase4ProjectSettings, error) {
	p, err := a.phase4SettingsPath(project)
	if err != nil {
		return phase4ProjectSettings{}, err
	}
	s := defaultPhase4Settings()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	if s.ModelRates == nil {
		s.ModelRates = map[string]phase4ModelRates{}
	}
	if s.BuilderContexts == nil {
		s.BuilderContexts = map[string]phase4ContextSetting{}
	}
	if s.ObserverContexts == nil {
		s.ObserverContexts = map[string]phase4ObserverContext{}
	}
	return s, validatePhase4Settings(s)
}
func validatePhase4Settings(s phase4ProjectSettings) error {
	if math.IsNaN(s.BudgetUSD) || math.IsInf(s.BudgetUSD, 0) || s.BudgetUSD < 0.01 || s.BudgetUSD > 100000000 {
		return errors.New("Agentic spending allowance must be between $0.01 and $100,000,000")
	}
	if s.MaxCPUTempC < 60 || s.MaxCPUTempC > 95 || s.MaxMemoryPercent < 60 || s.MaxMemoryPercent > 100 || s.MaxCPUPercent < 70 || s.MaxCPUPercent > 100 || s.CPUHighSeconds < 10 || s.CPUHighSeconds > 600 {
		return errors.New("resource supervision thresholds are outside safe configurable bounds")
	}
	if len(s.ModelRates) > 150 || len(s.BuilderContexts) > 150 || len(s.ObserverContexts) > 150 {
		return errors.New("too many model overrides")
	}
	for k, v := range s.ModelRates {
		if strings.TrimSpace(k) == "" || len(k) > 40 {
			return errors.New("invalid pricing model ID")
		}
		if math.IsNaN(v.InputUSDPerMillion) || math.IsNaN(v.OutputUSDPerMillion) || math.IsInf(v.InputUSDPerMillion, 0) || math.IsInf(v.OutputUSDPerMillion, 0) || v.InputUSDPerMillion < 0 || v.OutputUSDPerMillion < 0 || v.InputUSDPerMillion > 100000 || v.OutputUSDPerMillion > 100000 {
			return fmt.Errorf("invalid token prices for model %s", k)
		}
	}
	for k, v := range s.BuilderContexts {
		if strings.TrimSpace(k) == "" || len(k) > 40 {
			return errors.New("invalid context model ID")
		}
		if v.Mode != "automatic" && v.Mode != "manual" {
			return errors.New("Builder context mode must be automatic or manual")
		}
		if v.Mode == "manual" && (v.Tokens < 4096 || v.Tokens > 1048576) {
			return errors.New("manual Builder context must be 4096-1048576 tokens")
		}
	}
	for k, v := range s.ObserverContexts {
		if strings.TrimSpace(k) == "" || len(k) > 40 {
			return errors.New("invalid observer context model ID")
		}
		if v.Mode != "automatic" && v.Mode != "16k" && v.Mode != "64k" && v.Mode != "manual" {
			return errors.New("invalid Observer context mode")
		}
		if v.Mode == "manual" && (v.Tokens < 4096 || v.Tokens > 262144) {
			return errors.New("Observer context must be between 4096 and 262144")
		}
	}
	return nil
}
func (a *App) savePhase4Settings(project string, s phase4ProjectSettings) error {
	if err := validatePhase4Settings(s); err != nil {
		return err
	}
	p, err := a.phase4SettingsPath(project)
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
func phase4IsOllama(model ModelConfig) bool {
	return strings.EqualFold(model.Provider, "ollama") || strings.EqualFold(model.Adapter, "ollama_generate")
}
func (a *App) phase4ValidateSelected(s phase4ProjectSettings) error {
	if s.BuilderModelID == "" || s.ObserverModelID == "" {
		return errors.New("Select both an AI-Builder and an Observer AI before starting Agentic Mode")
	}
	if s.BuilderModelID == s.ObserverModelID {
		return errors.New("Builder and Observer must be different configured models")
	}
	builder, exists := a.findModel(s.BuilderModelID)
	if !exists {
		return errors.New("selected Builder model is missing")
	}
	observer, exists := a.findModel(s.ObserverModelID)
	if !exists {
		return errors.New("selected Observer model is missing")
	}
	if !phase4IsOllama(observer) {
		return errors.New("Agentic delegation currently requires a local Ollama Observer; cloud Observer support is deferred")
	}
	if !phase4IsOllama(builder) {
		rates, ok := s.ModelRates[s.BuilderModelID]
		if !ok || rates.InputUSDPerMillion <= 0 || rates.OutputUSDPerMillion <= 0 {
			return errors.New("Set positive input and output prices for this cloud Builder before starting; unknown prices must not default to zero")
		}
	}
	return nil
}
func (a *App) phase4ModelChoices() []map[string]any {
	a.mu.RLock()
	models := append([]ModelConfig{}, a.cfg.Models...)
	a.mu.RUnlock()
	choices := make([]map[string]any, 0, len(models))
	for _, m := range models {
		choices = append(choices, map[string]any{"id": modelIDString(m.ID), "label": m.Label, "provider": m.Provider, "modelName": m.ModelName, "local": phase4IsOllama(m)})
	}
	return choices
}
func (a *App) handlePhase4Settings(w http.ResponseWriter, r *http.Request) {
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
		s, err := a.loadPhase4Settings(project)
		if err != nil {
			http.Error(w, "Could not load Agentic model settings", 500)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"settings": s, "models": a.phase4ModelChoices()})
	case http.MethodPost:
		var next phase4ProjectSettings
		if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&next); err != nil {
			http.Error(w, "invalid Agentic model settings", 400)
			return
		}
		if err = validatePhase4Settings(next); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if next.BuilderModelID != "" || next.ObserverModelID != "" {
			if err = a.phase4ValidateSelected(next); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
		state := a.persistentAgenticSnapshot()
		if state.Project == project && (state.Status == "running" || state.Status == "pausing" || state.Status == "stopping") {
			http.Error(w, "pause the active Agentic task before changing its model settings", 409)
			return
		}
		// Changing models of an unfinished task is not silently supported; it
		// would make its staged context and token billing ambiguous.
		if state.Project == project && persistentAgenticActive(state.Status) && next.BuilderModelID != state.ModelID {
			http.Error(w, "finish the current Agentic task before changing Builder models", 409)
			return
		}
		if observerContext, ok := next.ObserverContexts[next.ObserverModelID]; ok && next.ObserverModelID != "" {
			tools, loadErr := a.phase2CalibrationAvailability(project)
			if loadErr != nil {
				http.Error(w, "could not read Observer context calibration", 500)
				return
			}
			if observerContext.Mode == "64k" && (!tools.Verified64K || tools.VerifiedModelID != next.ObserverModelID) {
				http.Error(w, "64K requires successful calibration of the selected Observer", 409)
				return
			}
			tools.ContextMode = observerContext.Mode
			if observerContext.Tokens >= 4096 {
				tools.ManualContext = observerContext.Tokens
			}
			if saveErr := a.saveAgenticPhase2Settings(project, tools); saveErr != nil {
				http.Error(w, "could not save per-model Observer context", 500)
				return
			}
		}
		if err = a.savePhase4Settings(project, next); err != nil {
			http.Error(w, "could not save Agentic settings", 500)
			return
		}
		writeJSON(w, 200, map[string]any{"settings": next, "models": a.phase4ModelChoices()})
	default:
		http.Error(w, "method not allowed", 405)
	}
}
