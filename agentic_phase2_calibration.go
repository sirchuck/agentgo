package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentgo/adapters"
)

type agenticPhase2CalibrationRequest struct {
	Confirm bool `json:"confirm"`
	Target  int  `json:"target"`
}
type agenticPhase2CalibrationResult struct {
	Target         int    `json:"target"`
	Verified       bool   `json:"verified"`
	PromptTokens   int    `json:"promptTokens"`
	DurationMillis int64  `json:"durationMillis"`
	Message        string `json:"message"`
}

func phase2ContextTestPrompt(target int, nonce string) string {
	// Deliberately long context; do not call without explicit confirmation.
	// The adapter's reported prompt_eval_count tells us whether enough tokens
	// were actually evaluated, rather than assuming bytes == tokens.
	count := target * 3 / 4
	var b strings.Builder
	fmt.Fprintf(&b, "CONTEXT CHECK: read start/middle/end checkpoint codes and return their values in order without additional text.\nCHECKPOINT: START=%s-A\n", nonce)
	for i := 0; i < count; i++ {
		if i == count/2 {
			fmt.Fprintf(&b, "\nCHECKPOINT: MID=%s-B\n", nonce)
		}
		b.WriteString("cobalt ")
	}
	fmt.Fprintf(&b, "\nCHECKPOINT: END=%s-C\nReturn only three checkpoint codes START MID END, no prose.", nonce)
	return b.String()
}
func (a *App) handleAgenticPhase2Calibration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, err := a.requireActiveProject()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var req agenticPhase2CalibrationRequest
	if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		http.Error(w, "invalid context test request", 400)
		return
	}
	if !req.Confirm {
		http.Error(w, "explicit confirmation is required before resource-intensive local AI tests", 400)
		return
	}
	if req.Target != 16384 && req.Target != 32768 && req.Target != 65536 {
		http.Error(w, "only 16K, 32K, and 64K are eligible for automatic testing", 400)
		return
	}
	selection, selectErr := a.loadPhase4Settings(project)
	if selectErr != nil {
		http.Error(w, "could not load Observer selection", 500)
		return
	}
	observer, ok := a.findModel(selection.ObserverModelID)
	if !ok {
		http.Error(w, "select an Observer model in Agentic settings first", 400)
		return
	}
	if !strings.EqualFold(observer.Adapter, "ollama_generate") && !strings.EqualFold(observer.Provider, "ollama") {
		http.Error(w, "select a local Ollama Observer model first", 400)
		return
	}
	modelConfig := a.adapterModelConfig(observer)
	original := modelConfig.ProviderOptions
	modelConfig.ProviderOptions = map[string]any{}
	for k, v := range original {
		modelConfig.ProviderOptions[k] = v
	}
	modelConfig.ProviderOptions["num_ctx"] = req.Target
	modelConfig.MaxOutputTokens = 96
	nonceBytes := make([]byte, 6)
	if _, err = rand.Read(nonceBytes); err != nil {
		http.Error(w, "entropy unavailable", 500)
		return
	}
	nonce := hex.EncodeToString(nonceBytes)
	prompt := phase2ContextTestPrompt(req.Target, nonce)
	started := time.Now()
	ctx, cancel := context.WithTimeout(a.withWorkModeUsage(r.Context()), 4*time.Minute)
	defer cancel()
	response, callErr := a.executeActivityAdapter(withModelActivityRole(ctx, "Observer"), modelConfig, adapters.Request{Instructions: "You are running a controlled local context retention calibration. Reply only with checkpoint codes. Do not change files or execute commands.", Messages: []adapters.Message{{Role: "user", Text: prompt}}})
	result := agenticPhase2CalibrationResult{Target: req.Target, DurationMillis: time.Since(started).Milliseconds()}
	if callErr != nil {
		result.Message = "Calibration failed or timed out: " + phase2CleanText(callErr.Error(), 200)
		writeJSON(w, 200, result)
		return
	}
	var provider struct {
		PromptEvalCount int `json:"prompt_eval_count"`
	}
	_ = json.Unmarshal([]byte(response.RawBody), &provider)
	result.PromptTokens = provider.PromptEvalCount
	// An actual context test must evaluate a substantial portion of target,
	// and retrieve beginning/middle/end codes from the same response.
	result.Verified = provider.PromptEvalCount >= req.Target*3/5 && strings.Contains(response.Text, nonce+"-A") && strings.Contains(response.Text, nonce+"-B") && strings.Contains(response.Text, nonce+"-C")
	if result.Verified {
		s, err := a.loadAgenticPhase2Settings(project)
		if err == nil {
			if s.VerifiedModelID != "" && s.VerifiedModelID != modelIDString(observer.ID) {
				s.Verified16K = false
				s.Verified32K = false
				s.Verified64K = false
			}
			s.VerifiedModelID = modelIDString(observer.ID)
			switch req.Target {
			case 16384:
				s.Verified16K = true
			case 32768:
				s.Verified32K = true
			case 65536:
				s.Verified64K = true
			}
			if err = a.saveAgenticPhase2Settings(project, s); err != nil {
				result.Verified = false
				result.Message = "Context test passed but could not save verified result"
			}
		}
	}
	if result.Message == "" {
		if result.Verified {
			result.Message = fmt.Sprintf("%dK context verified (evaluated %d prompt tokens, retained all checkpoint codes).", req.Target/1024, result.PromptTokens)
		} else {
			result.Message = fmt.Sprintf("Context not verified: %d prompt tokens evaluated, or checkpoint recall incomplete. Manual override remains available.", result.PromptTokens)
		}
	}
	writeJSON(w, 200, result)
}
func (a *App) phase2CalibrationAvailability(project string) (agenticPhase2Settings, error) {
	s, err := a.loadAgenticPhase2Settings(project)
	if err != nil {
		return s, err
	}
	selected, _ := a.loadPhase4Settings(project)
	observerID := strings.TrimSpace(selected.ObserverModelID)
	if s.VerifiedModelID != "" && s.VerifiedModelID != observerID {
		s.Verified16K = false
		s.Verified32K = false
		s.Verified64K = false
		s.VerifiedModelID = observerID
		if s.ContextMode == "64k" {
			s.ContextMode = "automatic"
		}
	}
	return s, nil
}
