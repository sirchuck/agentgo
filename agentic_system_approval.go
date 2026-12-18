package main

// R-007: system-install and privileged-operation consent. This is a conservative
// command checkpoint, not an OS privilege detector or a sandbox. In particular,
// build tools and project scripts can still have side effects; AgentGO never
// claims to make execution of arbitrary code safe.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
)

type agenticSystemApproval struct {
	CommandHash string `json:"commandHash"`
	CommandText string `json:"commandText"`
	Purpose     string `json:"purpose"`
	Reason      string `json:"reason"`
}

var (
	systemApprovalElevated      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:sudo|doas|pkexec|runas|msiexec|runas\.exe|systemctl|launchctl|sc\.exe|reg\.exe|dism(?:\.exe)?|set-executionpolicy|start-service|new-service|enable-windowsoptionalfeature)(?:$|[^a-z0-9_])`)
	systemApprovalInstaller     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:winget|choco|apt(?:-get)?|dnf|yum|zypper|pacman|dpkg|rpm|snap|flatpak|brew|port|scoop)(?:\.exe)?\s+(?:\S+\s+){0,2}(?:install|uninstall|remove|upgrade|add|update|reinstall)(?:$|[\s"'])`)
	systemApprovalGlobalPackage = regexp.MustCompile(`(?i)(?:npm|pnpm|yarn)\s+(?:\S+\s+){0,4}(?:-g|--global)(?:$|\s)|(?:npm|pnpm|yarn)\s+(?:-g|--global)(?:\s|$)|(?:pip(?:3)?|python(?:3)?\s+-m\s+pip)\s+install\b`)
	systemApprovalPurpose       = regexp.MustCompile(`(?i)\b(?:install|uninstall|elevat(?:e|ed|ion)|privileg(?:e|ed)|administrator|system[ -]wide|change\s+(?:system|firewall|registry|service)|update\s+(?:operating\s+system|system\s+packages)|modify\s+(?:system|registry|services))\b`)
	systemApprovalOpaque        = regexp.MustCompile(`(?i)(?:\b(?:-c|/c|-command|-encodedcommand|--eval)\b|\.\s*(?:sh|ps1|bat|cmd)\b|\$\(|` + "`" + `|\|\s*(?:sh|bash|powershell|pwsh)\b)`)
)

func agenticSystemCommandHash(cmd workModeAgenticCommand) string {
	normalized := normalizeWorkModeAgenticCommand(cmd)
	b, _ := json.Marshal(normalized)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func agenticSystemCommandText(command workModeAgenticCommand) string {
	command = normalizeWorkModeAgenticCommand(command)
	if command.Type == workModeAgenticCommandShell {
		return command.Script
	}
	if len(command.Args) == 0 {
		return command.Executable
	}
	// Display only. Execution still uses the exact original argument array.
	b, _ := json.Marshal(command.Args)
	return command.Executable + " " + string(b)
}

// This risk screen deliberately has a small set of high-impact categories,
// rather than an ever-growing list of programming languages. Unknown opaque
// invocations are escalated, and a model-provided purpose never overrides a
// detected privileged command.
func agenticSystemApprovalReason(command workModeAgenticCommand) string {
	cmd := normalizeWorkModeAgenticCommand(command)
	if commandLooksEmpty(cmd) {
		return ""
	}
	text := strings.TrimSpace(cmd.Executable + " " + strings.Join(cmd.Args, " "))
	if cmd.Type == workModeAgenticCommandShell {
		text = cmd.Script
	}
	lower := strings.ToLower(text)
	exe := strings.ToLower(strings.TrimSuffix(filepath.Base(cmd.Executable), ".exe"))
	if systemApprovalElevated.MatchString(text) || strings.Contains(lower, "-verb runas") || strings.Contains(lower, "--privileged") {
		return "Privileged system operation or administrator-level command"
	}
	if systemApprovalInstaller.MatchString(text) || systemApprovalGlobalPackage.MatchString(text) || exe == "msiexec" {
		return "Software installation, package management or system-wide dependency change"
	}
	// For previously unknown package managers, inspect operation verbs rather
	// than maintaining a programming-language-specific build-command catalog.
	// A normal local npm/pnpm/yarn install is handled separately; global ones
	// were already caught above. Other install verbs are conservatively reviewed.
	if cmd.Type == workModeAgenticCommandDirect {
		for _, arg := range cmd.Args {
			verb := strings.ToLower(strings.TrimSpace(arg))
			if verb == "install" || verb == "uninstall" || verb == "reinstall" || verb == "upgrade" {
				if (exe == "npm" || exe == "yarn" || exe == "pnpm") && (verb == "install") && !strings.Contains(lower, "--global") && !strings.Contains(lower, " -g") {
					break // routine project-local dependency operation
				}
				return "Package installation or potentially system-changing operation"
			}
		}
	}
	// Local JavaScript dependency resolution is a routine project operation;
	// it is not treated as a system-wide installer unless global/prefix flags,
	// an elevated command, or an explicit host-administration purpose is present.
	if cmd.Type == workModeAgenticCommandDirect && (exe == "npm" || exe == "pnpm" || exe == "yarn") && len(cmd.Args) > 0 {
		verb := strings.ToLower(cmd.Args[0])
		if (verb == "install" || verb == "ci" || verb == "add") && !strings.Contains(lower, "--prefix") && !strings.Contains(lower, "--global") && !strings.Contains(lower, " -g") {
			purpose := strings.ToLower(cmd.Purpose)
			if purpose == "" || !systemApprovalPurpose.MatchString(purpose) || strings.Contains(purpose, "project dependencies") || strings.Contains(purpose, "project packages") || strings.Contains(purpose, "local dependencies") {
				return ""
			}
		}
	}
	if systemApprovalPurpose.MatchString(cmd.Purpose) {
		return "Builder described an installation or system administration operation"
	}
	if strings.Contains(lower, "curl ") && strings.Contains(lower, "| sh") || strings.Contains(lower, "wget ") && strings.Contains(lower, "| bash") {
		return "Downloaded script execution requires a user decision"
	}
	// An arbitrary script can hide privileged actions; never treat a shell
	// wrapper around source code or an installer as a simple build command.
	if cmd.Type == workModeAgenticCommandDirect {
		if exe == "python" || exe == "python3" || exe == "node" || exe == "ruby" || exe == "perl" || exe == "pwsh" || exe == "powershell" || exe == "cmd" || exe == "bash" || exe == "sh" {
			for _, arg := range cmd.Args {
				switch strings.ToLower(strings.TrimSpace(arg)) {
				case "-c", "/c", "-e", "--eval", "-command", "-encodedcommand", "-file":
					return "Inline interpreter code or script execution needs review"
				}
			}
		}
		if exe == "powershell" || exe == "pwsh" || exe == "cmd" || exe == "bash" || exe == "sh" || exe == "wscript" || exe == "cscript" || exe == "python" || exe == "python3" || exe == "node" {
			if systemApprovalOpaque.MatchString(text) {
				return "Opaque script or command interpreter may change the host"
			}
		}
		if strings.HasSuffix(exe, ".msi") || strings.HasSuffix(exe, ".ps1") || strings.HasSuffix(exe, ".bat") || strings.HasSuffix(exe, ".cmd") || strings.HasSuffix(exe, ".sh") {
			return "Uninspected script or installer may change the host"
		}
	}
	if cmd.Type == workModeAgenticCommandShell {
		if systemApprovalOpaque.MatchString(text) || strings.ContainsAny(text, ";|`\n") || strings.Contains(text, "&&") || strings.Contains(text, "||") {
			return "Complex shell expression requires review before execution"
		}
		// Shell commands with simple build/test intent and no shell control
		// syntax remain usable; this does not imply OS-level containment.
	}
	return ""
}

func agenticMakeSystemApproval(command workModeAgenticCommand) *agenticSystemApproval {
	reason := agenticSystemApprovalReason(command)
	if reason == "" {
		return nil
	}
	text := agenticSystemCommandText(command)
	if len(text) > 6000 {
		text = text[:6000] + "…"
	}
	purpose := strings.TrimSpace(command.Purpose)
	if len(purpose) > 1000 {
		purpose = purpose[:1000] + "…"
	}
	return &agenticSystemApproval{CommandHash: agenticSystemCommandHash(command), CommandText: text, Purpose: purpose, Reason: reason}
}

// continuePersistentSystemDecision executes exactly the command bound to the
// authenticated one-time approval. No Builder call can run ahead of this step.
// Denials are also returned to Builder, allowing it to choose another path.
func (a *App) continuePersistentSystemDecision(ctx context.Context, previous persistentAgenticState, command workModeAgenticCommand, approve bool, runSerial uint64) {
	id, project, taskID := previous.SessionID, previous.Project, previous.TaskID
	defer func() {
		if failure := recover(); failure != nil {
			a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
				s.Status = "failed"
				s.LastError = "system approval continuation encountered an error"
			})
		}
	}()
	if ctx.Err() != nil {
		a.finishCancelledPersistentAgentic(id)
		return
	}
	var prompt string
	if !approve {
		task, _, err := a.loadAgenticWorkspaceTask(project, taskID)
		if err != nil {
			a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
				s.Status = "needs_input"
				s.Message = "Could not load rejected command: " + err.Error()
			})
			return
		}
		_, err = a.clearAgenticPendingCommand(project, taskID, agenticWorkspaceStatusNeedsUserInput, "User rejected system installation/change; no command executed.", true)
		if err != nil {
			a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
				s.Status = "needs_input"
				s.Message = "Could not record command rejection: " + err.Error()
			})
			return
		}
		_, _ = a.appendAgenticAuditRecord(project, taskID, agenticAuditRecord{Kind: agenticAuditKindApproval, Decision: "denied", Status: "denied", Message: "User declined R-007 system operation; no command executed.", Command: cloneWorkModeAgenticCommand(&command)})
		prompt = buildAgenticCommandResultPrompt("AGENTGO SYSTEM CHANGE REJECTED", "User declined this installation or privileged system operation. Do not repeat it without a new request; find a safe alternative or ask for guidance.", &task, command, nil, true)
	} else {
		if err := a.phase4AwaitResources(ctx, id); err != nil {
			a.finishCancelledPersistentAgentic(id)
			return
		}
		var execution agenticExecutionResult
		if previous.Mode == workModeAgenticModeFull {
			_, out, task, review, autoContinue, err := a.executeAgenticFullStoredCommand(project, taskID, true)
			if err != nil {
				a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
					s.Status = "needs_input"
					s.Message = "Approved operation could not start: " + err.Error()
				})
				return
			}
			execution = out
			prompt = agenticFullContinuationPrompt(task, command, execution)
			a.updatePersistentAgentic(id, func(s *persistentAgenticState) { s.Workspace = &review })
			if !autoContinue {
				a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
					s.Status = "needs_input"
					s.Message = "Approved command stopped before completion; review its output."
				})
				return
			}
		} else {
			task, _, err := a.loadAgenticWorkspaceTask(project, taskID)
			if err != nil {
				a.updatePersistentAgentic(id, func(s *persistentAgenticState) { s.Status = "needs_input"; s.Message = err.Error() })
				return
			}
			_, out, review, err := a.executeAgenticSemiStoredCommand(project, taskID, agenticSemiAuthorizationUser, agenticSemiDecisionAllowOnce, true)
			if err != nil {
				a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
					s.Status = "needs_input"
					s.Message = "Approved command failed: " + err.Error()
				})
				return
			}
			execution = out
			prompt = agenticSemiContinuationPrompt(task, "User approved once", command, &execution)
			a.updatePersistentAgentic(id, func(s *persistentAgenticState) { s.Workspace = &review })
		}
		a.noteAgenticExecution(project, taskID, execution.Status, execution.DurationMillis, execution.ExitCode)
		if execution.Cancelled || execution.TimedOut {
			a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
				s.Status = "needs_input"
				s.Message = "Approved command interrupted; review staged files and output."
			})
			return
		}
		// Re-index source changes made by the approved command before sending
		// any new prompt to Builder, consistent with Phase 6 checkpoints.
		current := a.persistentAgenticSnapshot()
		if current.Workspace != nil {
			notes, err := a.phase6ReviewWorkspaceDelta(ctx, project, taskID, *current.Workspace)
			if ctx.Err() != nil {
				a.finishCancelledPersistentAgentic(id)
				return
			}
			if err != nil {
				a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
					s.Status = "needs_input"
					s.Message = "Observer checkpoint incomplete: " + phase6CleanError(err)
				})
				return
			}
			if notes != "" {
				prompt += "\nOBSERVER SOURCE KNOWLEDGE AFTER COMMAND:\n" + notes
			}
		}
	}
	if _, err := a.saveAgenticLatestCommandResult(project, taskID, prompt); err != nil {
		a.updatePersistentAgentic(id, func(s *persistentAgenticState) {
			s.Status = "needs_input"
			s.Message = "Could not save command continuity: " + err.Error()
		})
		return
	}
	if ctx.Err() != nil {
		a.finishCancelledPersistentAgentic(id)
		return
	}
	vision := false
	if settings, err := a.phase2CalibrationAvailability(project); err == nil {
		vision = settings.DesktopVision
	}
	a.drivePersistentAgentic(ctx, id, project, workModeRequest{ModelID: previous.ModelID, Prompt: prompt, Agentic: workModeAgenticRequest{Enabled: true, Mode: previous.Mode, MaxRuns: previous.MaxRuns, TaskID: taskID, Continuation: true, ScreenshotEnabled: vision}}, runSerial)
}
