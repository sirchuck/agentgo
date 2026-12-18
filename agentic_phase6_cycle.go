package main

// AgentGO's synchronous Phase 6 cycle. Builder writes -> verified knowledge
// invalidation -> Observer inspects current source and updates SQLite ->
// optional approved command/test -> next cloud Builder request.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

func phase6Continuation(req workModeRequest, taskID, prompt string) workModeRequest {
	return workModeRequest{ModelID: req.ModelID, Prompt: prompt, Agentic: workModeAgenticRequest{
		Enabled: true, Mode: req.Agentic.Mode, MaxRuns: req.Agentic.MaxRuns, TaskID: taskID,
		Continuation: true, ScreenshotEnabled: req.Agentic.ScreenshotEnabled}}
}
func (a *App) phase6BuilderTool(ctx context.Context, project, taskID string, tool phase6ToolRequest, edit phase6LineEdit) (string, error) {
	switch tool.Action {
	case "preview_edit":
		result, err := a.phase6ExecuteEdit(ctx, project, taskID, edit, false)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(result)
		return string(b), nil
	case "get_diff":
		return a.phase6GetStagedDiff(project, taskID, tool.File)
	case "validate_changes":
		return a.phase6ValidateChangedSource(ctx, project, taskID, tool.File)
	case "trace_dependencies":
		refs, err := a.phase6RunSourceTool(ctx, project, taskID, phase6ToolRequest{Action: "find_references", Query: tool.Query, Limit: tool.Limit, Cursor: tool.Cursor})
		if err != nil {
			return "", err
		}
		notes, err := a.phase6SearchNotes(ctx, project, tool.Query, 20)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(map[string]any{"source_references": refs, "related_notes": notes, "warning": "References are textual heuristics, not complete proof of dependency or orphaned code."})
		return string(b), nil
	default:
		response, err := a.phase6RunSourceTool(ctx, project, taskID, tool)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(response)
		return string(b), nil
	}
}
func (a *App) phase6ReviewChanges(ctx context.Context, project, taskID string, files []string) (string, error) {
	if taskID == "" {
		return "", errors.New("no staged task for Observer review")
	}
	if len(files) > 10000 {
		return "", errors.New("too many changed files for one Observer checkpoint")
	}
	reports := []map[string]any{}
	count := 0
	for _, rel := range files {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !phase6AllowedPath(rel) {
			continue
		}
		if a.phase6KnowledgeIsCurrent(ctx, project, taskID, rel) {
			continue
		}
		if err := a.phase6MarkFileChanged(ctx, project, taskID, rel); err != nil {
			// Non-text artifacts may be returned by Builder, but are not source-code notes.
			a.logf("system", "warn", "Phase 6 knowledge skipped non-text file %s: %v", rel, err)
			continue
		}
		if err := a.phase6EnqueueFile(ctx, project, taskID, rel); err != nil {
			return "", err
		}
		assignment := "Review the ENTIRE newly changed staged source file " + rel + " using every queued JSON source packet. Identify complete function boundaries, modified responsibilities, affected dependencies and possible errors. Never treat a packet boundary as a syntax defect. Save indexed notes with AgentGO source hashes. Return at least one verified source finding about the changed file (file-level purpose is sufficient when no defect is found), plus concise review results, before Builder continues."
		report, err := a.runPhase2Observer(ctx, project, taskID, assignment, "review_code")
		if err != nil {
			return "", fmt.Errorf("Observer checkpoint for %s: %w", rel, err)
		}
		if report.Status != "completed" {
			return "", fmt.Errorf("Observer checkpoint for %s incomplete (%s); resume or review before Builder continues", rel, report.Status)
		}
		indexed, evidenceErr := a.phase6HasCurrentFinding(ctx, project, taskID, rel)
		if evidenceErr != nil {
			return "", evidenceErr
		}
		if !indexed {
			return "", fmt.Errorf("Observer completed reviewing %s but did not save a verified source note; keep knowledge stale until evidence is recorded", rel)
		}
		if err := a.phase6MarkReviewed(ctx, project, rel); err != nil {
			return "", err
		}
		reports = append(reports, map[string]any{"file": rel, "summary": phase6Trim(report.Summary, 1200), "findings": len(report.Findings), "status": report.Status})
		count++
	}
	b, _ := json.Marshal(map[string]any{"reviewed_files": count, "observer_reports": reports, "knowledge": "SQLite project knowledge updated. Builder should independently inspect any source it edits."})
	return string(b), nil
}

// Source files created/changed by ordinary Work Mode also invalidate indexed notes
// without demanding an Observer inference call in normal chat.
func (a *App) phase6NormalWriteNotice(ctx context.Context, project string, files []string) {
	for _, rel := range files {
		if !phase6AllowedPath(rel) {
			continue
		}
		if a.phase6KnowledgeIsCurrent(ctx, project, "", rel) {
			continue
		}
		if err := a.phase6MarkFileChanged(ctx, project, "", rel); err != nil {
			a.logf("system", "warn", "Phase 6 knowledge notice deferred for %s: %v", rel, err)
		}
	}
}

func (a *App) phase6ReviewWorkspaceDelta(ctx context.Context, project, taskID string, review agenticWorkspaceReview) (string, error) {
	paths := []string{}
	for _, change := range review.Changes {
		if !phase6AllowedPath(change.Path) {
			continue
		}
		if change.Kind == agenticWorkspaceChangeDeleted {
			if err := a.phase6MarkDeleted(ctx, project, change.Path); err != nil {
				return "", err
			}
			continue
		}
		if !change.Binary {
			paths = append(paths, change.Path)
		}
	}
	return a.phase6ReviewChanges(ctx, project, taskID, paths)
}
