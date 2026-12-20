package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentgo/adapters"
)

// Work Mode only advertises cancellation for adapters known to use the
// context attached to their HTTP request. This is connection cancellation,
// not a guarantee that the upstream provider stopped generating or billing.
func workModeCancellationMechanism(adapter string) string {
	switch strings.ToLower(strings.TrimSpace(adapter)) {
	case "openai_responses", "ollama_generate", "anthropic_messages", "gemini_generate_content",
		"openai_compatible", "xai_responses", "custom_json", "custom_multipart", "openai_image", "xai_image":
		return "connection"
	default:
		return ""
	}
}

func (a *App) setWorkModeActiveCancelLocked(modelID, projectName, executionID string, cancel context.CancelFunc, adapter string) {
	a.setActiveCancelLocked(modelID, projectName, executionID, cancel)
	entry := a.activeCancels[modelID]
	entry.CancelMethod = workModeCancellationMechanism(adapter)
	a.activeCancels[modelID] = entry
}

type workModeCancelAvailability struct {
	Available   bool   `json:"available"`
	ExecutionID string `json:"executionId,omitempty"`
	Method      string `json:"method,omitempty"`
}

func (a *App) workModeCancelSnapshotLocked(projectName string) workModeCancelAvailability {
	state, ok := a.workModeSessionsByProject[projectName]
	if !ok || (state.Status != workModeStatusRunning && state.Status != workModeStatusPausedAfterCurrent) || strings.TrimSpace(state.ExecutionID) == "" {
		return workModeCancelAvailability{}
	}
	for _, entry := range a.activeCancels {
		if entry.ProjectName == projectName && entry.ExecutionID == state.ExecutionID && entry.Cancel != nil && entry.CancelMethod != "" {
			return workModeCancelAvailability{Available: true, ExecutionID: state.ExecutionID, Method: entry.CancelMethod}
		}
	}
	return workModeCancelAvailability{}
}

func (a *App) workModeCancelSnapshot(projectName string) workModeCancelAvailability {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.workModeCancelSnapshotLocked(projectName)
}

// End a provider-truncated call without leaving a misleading running badge.
// Never change the status of an execution that was canceled or replaced.
func (a *App) finishWorkModeIncompleteCall(projectName, executionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, ok := a.workModeSessionsByProject[projectName]
	if !ok || state.ExecutionID != executionID || state.Status == workModeStatusCanceled || state.Status == workModeStatusEmergencyStopped {
		return
	}
	state.Status = workModeStatusFinalized
	state.ActiveCallOwner = workModeCallOwnerNone
	state.StageMessage = "Provider stopped at max_output_tokens; no automatic JSON repair was performed."
	a.setWorkModeSessionStateLocked(projectName, state)
}

func (a *App) workModeRequestCanceledLocked(projectName, executionID string) bool {
	state, ok := a.workModeSessionsByProject[projectName]
	return ok && strings.TrimSpace(executionID) != "" && state.ExecutionID == executionID && state.Status == workModeStatusCanceled
}

func (a *App) workModeRequestCanceled(projectName, executionID string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.workModeRequestCanceledLocked(projectName, executionID)
}

// Atomically end the cancelable provider/repair phase before applying output.
// A cancellation racing with response completion either wins (and nothing is
// applied) or returns a harmless stale-request conflict.
func (a *App) finishWorkModeCancelablePhase(projectName, executionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, ok := a.workModeSessionsByProject[projectName]
	if !ok || state.ExecutionID != executionID || state.Status == workModeStatusCanceled || state.Status == workModeStatusEmergencyStopped {
		return false
	}
	for key, entry := range a.activeCancels {
		if entry.ProjectName == projectName && entry.ExecutionID == executionID && entry.CancelMethod != "" {
			delete(a.activeCancels, key)
		}
	}
	return true
}

// Call only with a.mu held. An outdated execution ID is always a no-op.
func (a *App) cancelWorkModeCallLocked(projectName, executionID string) (workModeCancelAvailability, bool, bool) {
	snapshot := a.workModeCancelSnapshotLocked(projectName)
	if !snapshot.Available || snapshot.ExecutionID != executionID {
		return workModeCancelAvailability{}, false, false
	}
	canceledCalls := 0
	for key, entry := range a.activeCancels {
		if entry.ProjectName != projectName || entry.ExecutionID != executionID || entry.Cancel == nil || entry.CancelMethod == "" {
			continue
		}
		entry.Cancel()
		delete(a.activeCancels, key)
		canceledCalls++
	}
	if canceledCalls == 0 {
		return workModeCancelAvailability{}, false, false
	}
	state := a.workModeSessionsByProject[projectName]
	state.Status = workModeStatusCanceled
	state.ActiveCallOwner = workModeCallOwnerNone
	state.StageMessage = "Cancel Request: HTTP request context canceled; provider completion is not confirmed."
	a.setWorkModeSessionStateLocked(projectName, state)
	return snapshot, state.Mode == workModeModeAgenticStaged, true
}

func (a *App) handleWorkModeRequestCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	var req struct {
		ExecutionID string `json:"executionId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || strings.TrimSpace(req.ExecutionID) == "" {
		http.Error(w, "A valid executionId is required", http.StatusBadRequest)
		return
	}
	projectName, err := a.requireActiveProject()
	if err != nil {
		http.Error(w, "Select an active project first", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	snapshot, agentic, ok := a.cancelWorkModeCallLocked(projectName, strings.TrimSpace(req.ExecutionID))
	if !ok {
		a.mu.Unlock()
		http.Error(w, "The selected request is no longer cancelable. No other request was affected.", http.StatusConflict)
		return
	}
	a.mu.Unlock()

	// A persistent Agentic driver must not automatically schedule another
	// Builder request after its current one was interrupted. Keep staged work.
	if agentic {
		a.persistentAgenticMu.Lock()
		persistent := &a.persistentAgenticState
		if persistent.Project == projectName && persistent.Status == "running" && a.persistentAgenticCancel != nil {
			persistent.Status = "stopping"
			persistent.Message = "Cancel Request selected. Stopping Agentic continuation; staged work is preserved."
			persistent.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			persistent.Revision++
			if err := a.persistAgenticStateLocked(); err != nil {
				a.logf("system", "warn", "Could not persist canceled Agentic task: %v", err)
			}
			a.persistentAgenticCancel()
		}
		a.persistentAgenticMu.Unlock()
	}
	// A context cancellation is observable locally; a separate provider-side
	// cancellation response is NOT available for these connection-only adapters.
	// Do not report generation as stopped or claim a billing refund.
	attempt := "Requested cancellation of AgentGO's active HTTP request context (connection abort attempted)."
	if snapshot.Method == "provider" {
		attempt = "Requested cancellation through the adapter's provider cancellation mechanism."
	}
	providerStatus := "Not confirmed; no separate provider cancellation response was received."
	receipt := map[string]any{
		"ok":                        true,
		"cancellationRequested":     true,
		"executionId":               snapshot.ExecutionID,
		"method":                    snapshot.Method,
		"attemptedAction":           attempt,
		"providerConfirmed":         false,
		"providerResponseAvailable": false,
		"providerStatus":            providerStatus,
		"message":                   "AgentGO accepted cancellation for the selected request. Provider-side termination and billing are not confirmed.",
	}
	a.publishDiagnostics(diagnosticsEntry{
		Mode: "work_mode", Target: "Work Mode", Project: projectName, Stage: "Cancel Request",
		StatusMessage: "Best-effort cancellation requested; provider outcome not confirmed.",
		Reason:        "User requested cancellation of " + snapshot.ExecutionID + ". No automatic repair/retry. Already processed tokens may still be billed.",
		DetailsLabel:  "Cancellation result",
		Details:       fmt.Sprintf("Execution ID: %s\nMethod: %s\nAttempted: %s\nProvider: %s\nBilling: Unknown; tokens already processed may be billed.", snapshot.ExecutionID, snapshot.Method, attempt, providerStatus),
	})
	a.logf("work-mode", "warn", "User requested cancellation of Work Mode execution %s (project %s, mechanism=%s)", snapshot.ExecutionID, projectName, snapshot.Method)
	writeJSON(w, http.StatusOK, receipt)
}

var errWorkModeIncompleteOutput = errors.New("provider reported an incomplete response because max_output_tokens was reached")

func isWorkModeIncompleteOutputError(err error) bool {
	return errors.Is(err, errWorkModeIncompleteOutput)
}

// Work Mode must not spend an additional API call repairing a response that
// the provider has explicitly reported as truncated by its output ceiling.
// Detect this from the provider body rather than guessing from token counts.
func workModeIncompleteOutputError(resp adapters.Response) error {
	var payload struct {
		Status            string `json:"status"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	}
	if json.Unmarshal([]byte(resp.RawBody), &payload) != nil {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(payload.Status), "incomplete") || payload.IncompleteDetails == nil ||
		!strings.EqualFold(strings.TrimSpace(payload.IncompleteDetails.Reason), "max_output_tokens") {
		return nil
	}
	return fmt.Errorf("%w. AgentGO skipped automatic JSON repair to avoid another API charge. Reduce the requested output or adjust MaxOutput; the original response remains available in Diagnostics", errWorkModeIncompleteOutput)
}
