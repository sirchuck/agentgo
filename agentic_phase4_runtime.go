package main

// A1-005/A1-006: independent background resource supervision and estimated
// token spending checkpoints for persistent Agentic tasks. No Monitor-AI calls.
import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
)

type phase4Activity struct {
	Time  string `json:"time"`
	Actor string `json:"actor"`
	Event string `json:"event"`
}
type phase4ResumePoint struct {
	Prompt            string `json:"prompt"`
	TaskID            string `json:"taskId"`
	Continuation      bool   `json:"continuation"`
	ScreenshotEnabled bool   `json:"screenshotEnabled"`
}

func phase4ActivityAppend(s *persistentAgenticState, actor, event string) {
	event = strings.TrimSpace(event)
	if len(event) > 350 {
		event = event[:350] + "..."
	}
	if event == "" {
		return
	}
	s.Activity = append(s.Activity, phase4Activity{Time: time.Now().UTC().Format(time.RFC3339), Actor: actor, Event: event})
	if len(s.Activity) > 100 {
		s.Activity = append([]phase4Activity(nil), s.Activity[len(s.Activity)-100:]...)
	}
}
func (a *App) phase4TrackSpend(id, project, taskID string) {
	if taskID == "" {
		return
	}
	task, _, err := a.loadAgenticWorkspaceTask(project, taskID)
	if err != nil {
		return
	}
	usage := normalizeAgenticTaskTokenUsage(task.TokenUsage)
	a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
		inputDelta := usage.InputTokens - s.PricedInputTokens
		outputDelta := usage.OutputTokens - s.PricedOutputTokens
		if inputDelta < 0 {
			inputDelta = 0
		}
		if outputDelta < 0 {
			outputDelta = 0
		}
		cost := (float64(inputDelta)*s.InputRateUSDPerMillion + float64(outputDelta)*s.OutputRateUSDPerMillion) / 1000000
		if !math.IsNaN(cost) && !math.IsInf(cost, 0) && cost >= 0 {
			s.EstimatedSpendUSD += cost
		}
		s.PricedInputTokens = usage.InputTokens
		s.PricedOutputTokens = usage.OutputTokens
		s.PricedBuilderCalls = usage.BuilderCalls
		// Missing cloud rates never imply free usage or an estimated $0 bill.
		// Preserve the start-of-task pricing capability (or local zero-cost model).
		if s.CostEstimated && inputDelta+outputDelta > 0 {
			phase4ActivityAppend(s, "Cost", fmt.Sprintf("Builder tokens +%d input, +%d output; estimated total $%.4f of $%.2f authorized.", inputDelta, outputDelta, s.EstimatedSpendUSD, s.AllowedSpendUSD))
		}
	})
}
func (a *App) phase4CheckpointIfNeeded(id string, req workModeRequest) bool {
	current := a.persistentAgenticSnapshot()
	if current.SessionID != id || !current.CostEstimated || current.EstimatedSpendUSD < current.AllowedSpendUSD {
		return false
	}
	blocked := false
	a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
		if !s.CostEstimated || s.EstimatedSpendUSD < s.AllowedSpendUSD {
			return
		}
		s.Status = "budget_paused"
		s.Message = fmt.Sprintf("Estimated $%.2f spending checkpoint reached ($%.2f used). Authorize another $%.2f to continue this task.", s.AllowedSpendUSD, s.EstimatedSpendUSD, s.BudgetIncrementUSD)
		resumePrompt := req.Prompt
		for _, att := range req.TemporaryAttachments {
			if att.Name == "desktop-checkpoint.png" || att.Name == "desktop-resume.png" || att.Name == "host-desktop.png" {
				resumePrompt += "\nAgentGO budget pause: the previous screenshot attachment is not retained and may be stale. Request a fresh read-only desktop screenshot before planning any input. Never replay earlier actions."
				break
			}
		}
		s.BudgetResume = &phase4ResumePoint{Prompt: resumePrompt, TaskID: req.Agentic.TaskID, Continuation: req.Agentic.Continuation, ScreenshotEnabled: req.Agentic.ScreenshotEnabled}
		phase4ActivityAppend(s, "Budget", s.Message)
		blocked = true
	})
	return blocked
}
func phase4Unsafe(snapshot MonitorSnapshot, config phase4ProjectSettings, cpuSince *time.Time) (bool, string) {
	if snapshot.CPUTemperatureC != nil && *snapshot.CPUTemperatureC >= config.MaxCPUTempC {
		return true, fmt.Sprintf("CPU %.1f°C exceeds %.1f°C", *snapshot.CPUTemperatureC, config.MaxCPUTempC)
	}
	if snapshot.MemoryPercent != nil && *snapshot.MemoryPercent >= config.MaxMemoryPercent {
		return true, fmt.Sprintf("RAM %.1f%% exceeds %.1f%%", *snapshot.MemoryPercent, config.MaxMemoryPercent)
	}
	if snapshot.CPUPercent != nil && *snapshot.CPUPercent >= config.MaxCPUPercent {
		if cpuSince.IsZero() {
			*cpuSince = time.Now()
		}
		if time.Since(*cpuSince) >= time.Duration(config.CPUHighSeconds)*time.Second {
			return true, fmt.Sprintf("CPU %.1f%% sustained for %ds", *snapshot.CPUPercent, config.CPUHighSeconds)
		}
	} else {
		*cpuSince = time.Time{}
	}
	return false, ""
}
func (a *App) phase4ResourceWatcher(ctx context.Context, id, project string, config phase4ProjectSettings) {
	if a.monitor == nil {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var highSince time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := time.Now()
		snapshot, err := a.monitor.collect(now)
		if err != nil {
			a.logf("system", "warn", "Agentic resource supervision could not collect sample: %v", err)
			continue
		}
		unsafe, reason := phase4Unsafe(snapshot, config, &highSince)
		// Clear only after hysteresis to avoid rapid pause/resume oscillation.
		s := a.persistentAgenticSnapshot()
		if s.SessionID != id {
			return
		}
		if s.ResourceHold && !unsafe {
			if snapshot.CPUTemperatureC != nil && *snapshot.CPUTemperatureC > config.MaxCPUTempC-7 {
				unsafe = true
				reason = "waiting for CPU cooldown"
			}
			if snapshot.MemoryPercent != nil && *snapshot.MemoryPercent > config.MaxMemoryPercent-6 {
				unsafe = true
				reason = "waiting for memory headroom"
			}
		}
		if unsafe != s.ResourceHold {
			a.updatePersistentAgentic(id, func(state *persistentAgenticState) {
				state.ResourceHold = unsafe
				state.ResourceReason = reason
				if unsafe {
					phase4ActivityAppend(state, "Monitor", "Resource supervisor requested pause at next safe boundary: "+reason)
				} else {
					phase4ActivityAppend(state, "Monitor", "Resources recovered; Agentic execution may continue")
				}
			})
		}
	}
}
func (a *App) phase4AwaitResources(ctx context.Context, id string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s := a.persistentAgenticSnapshot()
		if s.SessionID != id {
			return context.Canceled
		}
		if !s.ResourceHold {
			if s.Status == "resource_paused" {
				a.updatePersistentAgentic(id, func(st *persistentAgenticState) {
					st.Status = "running"
					st.Message = "Resources recovered; resuming Agentic task."
				})
			}
			return nil
		}
		if s.Status != "resource_paused" {
			a.updatePersistentAgentic(id, func(st *persistentAgenticState) {
				st.Status = "resource_paused"
				st.Message = "Waiting for safe hardware conditions: " + st.ResourceReason
			})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}
