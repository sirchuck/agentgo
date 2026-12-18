package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentgo/adapters"
)

const workModeUsageFilename = ".work-mode-usage.json"

// This generation belongs to the user's persistent Work Mode session. Browser
// ownership, projects and individual Agentic runs do not reset it.
type workModeUsageFile struct {
	Version                 int    `json:"version"`
	SessionID               string `json:"sessionId"`
	StartedAt               string `json:"startedAt"`
	UpdatedAt               string `json:"updatedAt"`
	Requests                int64  `json:"requests"`
	BuilderRequests         int64  `json:"builderRequests"`
	ObserverRequests        int64  `json:"observerRequests"`
	InputTokens             int64  `json:"inputTokens"`
	OutputTokens            int64  `json:"outputTokens"`
	EstimatedInputTokens    int64  `json:"estimatedInputTokens"`
	EstimatedOutputTokens   int64  `json:"estimatedOutputTokens"`
	EstimatedInputRequests  int64  `json:"estimatedInputRequests"`
	EstimatedOutputRequests int64  `json:"estimatedOutputRequests"`
	UnknownInputRequests    int64  `json:"unknownInputRequests"`
	UnknownOutputRequests   int64  `json:"unknownOutputRequests"`
	TextOnlyInputEstimates  int64  `json:"textOnlyInputEstimates"`
}

type workModeUsageContextKey struct{}
type workModeUsageScope struct{ ID string }

func (a *App) loadWorkModeUsageLocked() error {
	if a.workModeUsageLoaded {
		return nil
	}
	a.mu.RLock()
	root := strings.TrimSpace(a.cfg.WorkRoot)
	a.mu.RUnlock()
	if root == "" {
		return errors.New("Work Mode usage requires a workspace")
	}
	target := filepath.Join(root, workModeUsageFilename)
	if err := rejectSymlinkPath(root, target); err != nil {
		return err
	}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return a.newWorkModeUsageLocked()
	}
	if err != nil {
		return err
	}
	var saved workModeUsageFile
	if len(data) > 1<<20 || json.Unmarshal(data, &saved) != nil || saved.Version != 1 || saved.SessionID == "" || saved.StartedAt == "" {
		return errors.New("saved Work Mode usage could not be read")
	}
	for _, n := range []int64{saved.Requests, saved.BuilderRequests, saved.ObserverRequests, saved.InputTokens, saved.OutputTokens, saved.EstimatedInputTokens, saved.EstimatedOutputTokens, saved.EstimatedInputRequests, saved.EstimatedOutputRequests, saved.UnknownInputRequests, saved.UnknownOutputRequests, saved.TextOnlyInputEstimates} {
		if n < 0 {
			return errors.New("saved Work Mode usage contains invalid counts")
		}
	}
	a.workModeUsage = saved
	a.workModeUsageLoaded = true
	return nil
}

func (a *App) saveWorkModeUsageLocked(saved workModeUsageFile) error {
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	a.mu.RLock()
	root := strings.TrimSpace(a.cfg.WorkRoot)
	a.mu.RUnlock()
	if root == "" {
		return errors.New("Work Mode usage requires a workspace")
	}
	return atomicWriteFileUnderRoot(root, filepath.Join(root, workModeUsageFilename), append(data, '\n'), 0600)
}

func (a *App) newWorkModeUsageLocked() error {
	id, err := newActiveSessionID()
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	saved := workModeUsageFile{Version: 1, SessionID: id, StartedAt: now, UpdatedAt: now}
	if err = a.saveWorkModeUsageLocked(saved); err != nil {
		return err
	}
	a.workModeUsage = saved
	a.workModeUsageLoaded = true
	a.workModeUsageSaveError = false
	return nil
}

func (a *App) resetWorkModeUsage() error {
	a.workModeUsageMu.Lock()
	defer a.workModeUsageMu.Unlock()
	return a.newWorkModeUsageLocked()
}

func (a *App) withWorkModeUsage(ctx context.Context) context.Context {
	if scope, ok := ctx.Value(workModeUsageContextKey{}).(workModeUsageScope); ok && scope.ID != "" {
		return ctx
	}
	a.workModeUsageMu.Lock()
	err := a.loadWorkModeUsageLocked()
	id := a.workModeUsage.SessionID
	a.workModeUsageMu.Unlock()
	if err != nil {
		a.logf("system", "warning", "Could not initialize Work Mode usage: %v", err)
		return ctx
	}
	return context.WithValue(ctx, workModeUsageContextKey{}, workModeUsageScope{ID: id})
}

func copyWorkModeUsage(ctx, from context.Context) context.Context {
	if scope, ok := from.Value(workModeUsageContextKey{}).(workModeUsageScope); ok {
		return context.WithValue(ctx, workModeUsageContextKey{}, scope)
	}
	return ctx
}

type workModeUsageCollector struct {
	mu       sync.Mutex
	attempts []adapters.RequestUsage
}

func (c *workModeUsageCollector) observe(usage adapters.RequestUsage) {
	c.mu.Lock()
	c.attempts = append(c.attempts, usage)
	c.mu.Unlock()
}

func (a *App) recordWorkModeUsage(ctx context.Context, req adapters.Request, attempts []adapters.RequestUsage, response adapters.Response, callErr error) {
	scope, ok := ctx.Value(workModeUsageContextKey{}).(workModeUsageScope)
	if !ok || scope.ID == "" || len(attempts) == 0 {
		return
	}
	inputEstimate, textOnly := modelActivityEstimate(req)
	role, _ := ctx.Value(modelActivityRoleKey{}).(string)
	a.workModeUsageMu.Lock()
	defer a.workModeUsageMu.Unlock()
	if err := a.loadWorkModeUsageLocked(); err != nil {
		a.logf("system", "warning", "Could not record Work Mode usage: %v", err)
		return
	}
	if a.workModeUsage.SessionID != scope.ID {
		return // An old completion must never enter a newly restarted session.
	}
	saved := a.workModeUsage
	for i, attempt := range attempts {
		usage := attempt.Tokens
		last := i == len(attempts)-1
		if last && callErr == nil {
			if response.TokenUsage.InputReported {
				usage.InputTokens, usage.InputReported = response.TokenUsage.InputTokens, true
			}
			if response.TokenUsage.OutputReported {
				usage.OutputTokens, usage.OutputReported = response.TokenUsage.OutputTokens, true
			}
		}
		saved.Requests++
		if role == "Observer" {
			saved.ObserverRequests++
		} else {
			saved.BuilderRequests++
		}
		if usage.InputReported && usage.InputTokens >= 0 {
			saved.InputTokens += int64(usage.InputTokens)
		} else if attempt.StatusCode > 0 {
			saved.EstimatedInputTokens += int64(inputEstimate)
			saved.EstimatedInputRequests++
			if textOnly {
				saved.TextOnlyInputEstimates++
			}
		} else {
			saved.UnknownInputRequests++ // A transport failure may never reach the provider.
		}
		if usage.OutputReported && usage.OutputTokens >= 0 {
			saved.OutputTokens += int64(usage.OutputTokens)
		} else if last && callErr == nil && strings.TrimSpace(response.Text) != "" {
			saved.EstimatedOutputTokens += int64(estimateTextTokens(response.Text))
			saved.EstimatedOutputRequests++
		} else {
			saved.UnknownOutputRequests++
		}
	}
	saved.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	a.workModeUsage = saved
	if err := a.saveWorkModeUsageLocked(saved); err != nil {
		a.workModeUsageSaveError = true
		a.logf("system", "warning", "Work Mode usage is in memory but could not be saved: %v", err)
	} else {
		a.workModeUsageSaveError = false
	}
}

func (a *App) handleWorkModeUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	a.workModeUsageMu.Lock()
	err := a.loadWorkModeUsageLocked()
	saved, unsaved := a.workModeUsage, a.workModeUsageSaveError
	a.workModeUsageMu.Unlock()
	if err != nil {
		http.Error(w, "Could not load Work Mode usage", http.StatusInternalServerError)
		return
	}
	note := "Counts include Work Mode Builder and Observer request attempts since tracking began. Earlier r526 usage is unavailable. Reported input includes provider-reported cached input. Estimates cover text only. Unknown usage is excluded from token totals."
	if unsaved {
		note += " Current totals could not be saved and may be lost if AgentGO restarts."
	}
	writeJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
		workModeUsageFile
		TrackingNote string `json:"trackingNote"`
	}{OK: true, workModeUsageFile: saved, TrackingNote: note})
}

func workModeUsageError(err error) error {
	return fmt.Errorf("could not restart Work Mode usage: %w", err)
}
