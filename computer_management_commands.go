package main

// The host runner uses explicit executable/argument arrays. It does not turn a
// folder grant into a shell or operating-system sandbox, or bypass Windows UAC.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const cmmCommandDefaultMinutes = 60
const cmmCommandMaximumMinutes = 1440
const cmmCommandOutputLimit = 64 << 10

var cmmErrHostApprovalRequired = errors.New("this exact host action needs approval for this project")

type cmmHostOperation struct {
	Command         computerManagementCommand `json:"command"`
	PID             int                       `json:"pid,omitempty"`
	ProcessIdentity string                    `json:"processIdentity,omitempty"`
	Force           bool                      `json:"force,omitempty"`
	TimeoutMinutes  int                       `json:"timeoutMinutes,omitempty"`
	RequireReview   bool                      `json:"-"`
	BrowserRequest  bool                      `json:"-"`
}
type cmmCommandSettings struct {
	TimeoutMinutes int `json:"timeoutMinutes"`
}
type cmmCommandResult struct {
	OperationID      string                    `json:"operationId"`
	Project          string                    `json:"project"`
	Action           string                    `json:"action"`
	Status           string                    `json:"status"`
	Command          computerManagementCommand `json:"command"`
	PID              int                       `json:"pid,omitempty"`
	ProcessIdentity  string                    `json:"processIdentity,omitempty"`
	TimeoutMinutes   int                       `json:"timeoutMinutes"`
	StartedAt        string                    `json:"startedAt,omitempty"`
	Deadline         string                    `json:"deadline,omitempty"`
	FinishedAt       string                    `json:"finishedAt,omitempty"`
	Output           string                    `json:"output,omitempty"`
	OutputBytes      int64                     `json:"outputBytes,omitempty"`
	Truncated        bool                      `json:"truncated"`
	ExitCode         *int                      `json:"exitCode,omitempty"`
	Error            string                    `json:"error,omitempty"`
	Warning          string                    `json:"warning,omitempty"`
	ApprovalRequired bool                      `json:"approvalRequired,omitempty"`
	Request          *computerManagementReview `json:"request,omitempty"`
	NetworkRequests  []cmmNetworkReview        `json:"networkRequests,omitempty"`
}
type cmmCommandExecution struct {
	Result            cmmCommandResult
	Context           context.Context
	Operation         cmmHostOperation
	Lease, Generation string
	Cancel            context.CancelFunc
	PendingExtension  bool
	Extend            chan time.Duration
	Collector         *agenticOutputCollector
	Configured        []terminalEnvironment
	Secrets           []string
}
type cmmCommandRuntime struct {
	Active  *cmmCommandExecution
	Results []cmmCommandResult
}
type cmmHostResponse struct {
	OK         bool               `json:"ok"`
	Project    string             `json:"project"`
	Generation string             `json:"generation"`
	Settings   cmmCommandSettings `json:"settings"`
	Active     *cmmCommandResult  `json:"active"`
	Results    []cmmCommandResult `json:"results"`
}
type cmmProcessInspectionResult struct {
	OK        bool             `json:"ok"`
	Processes []cmmProcessInfo `json:"processes,omitempty"`
	Process   *cmmProcessInfo  `json:"process,omitempty"`
	Truncated bool             `json:"truncated"`
}
type cmmHostRequest struct {
	Project        string           `json:"project"`
	Generation     string           `json:"generation"`
	Action         string           `json:"action"`
	Operation      cmmHostOperation `json:"operation,omitempty"`
	Filter         string           `json:"filter,omitempty"`
	PID            int              `json:"pid,omitempty"`
	TimeoutMinutes int              `json:"timeoutMinutes,omitempty"`
	OperationID    string           `json:"operationId,omitempty"`
	Minutes        int              `json:"minutes,omitempty"`
}

func (a *App) cmmLoadCommandSettings(project string) (cmmCommandSettings, error) {
	settings := cmmCommandSettings{TimeoutMinutes: cmmCommandDefaultMinutes}
	base, err := a.projectSettingsDir(project)
	if err != nil {
		return settings, err
	}
	f, err := os.Open(filepath.Join(base, "computer-management-runtime.json"))
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 4097))
	d.DisallowUnknownFields()
	if err = d.Decode(&settings); err != nil {
		return settings, errors.New("the Computer Management command timeout settings are invalid")
	}
	var extra any
	if d.Decode(&extra) != io.EOF || settings.TimeoutMinutes < 1 || settings.TimeoutMinutes > cmmCommandMaximumMinutes {
		return settings, errors.New("the Computer Management command timeout settings are invalid")
	}
	return settings, nil
}
func (a *App) cmmSaveCommandSettings(project string, minutes int) error {
	if minutes < 1 || minutes > cmmCommandMaximumMinutes {
		return errors.New("choose a command timeout from 1 to 1440 minutes")
	}
	base, err := a.projectSettingsDir(project)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(base, 0700); err != nil {
		return err
	}
	b, _ := json.Marshal(cmmCommandSettings{TimeoutMinutes: minutes})
	return atomicWriteFile(filepath.Join(base, "computer-management-runtime.json"), append(b, '\n'), 0600)
}
func (a *App) cmmCommandConsent(project, lease, generation string) error {
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err := a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return err
	}
	if _, err := a.loadComputerManagementGrants(project); err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	if _, err := a.cmmFolderGrantsLocked(); err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	if _, err := a.cmmNetworkGrantsLocked(); err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	return nil
}
func cmmHostOperationKey(op cmmHostOperation) string {
	return fmt.Sprintf("%s\x00%d\x00%s\x00%t\x00%d", computerManagementCommandKey(op.Command), op.PID, op.ProcessIdentity, op.Force, op.TimeoutMinutes)
}
func (a *App) cmmNormalizeHostOperation(project string, op cmmHostOperation) (cmmHostOperation, error) {
	if !cmmHostProcessesAvailable() {
		return op, errors.New("host commands are supported on Windows and Linux")
	}
	if op.Force {
		if op.Command.Action != "stop" && op.Command.Action != "force-stop" {
			return op, errors.New("force is only valid for an explicit force-stop")
		}
		op.Command.Action = "force-stop"
	}
	if op.Command.Action == "force-stop" {
		op.Force = true
	}
	switch op.Command.Action {
	case "run", "start", "stop", "force-stop":
	default:
		return op, errors.New("use run, start, stop or force-stop; inspect processes separately")
	}
	var err error
	op.Command, err = a.normalizeComputerManagementCommand(op.Command)
	if err != nil {
		return op, err
	}
	settings, e := a.cmmLoadCommandSettings(project)
	if e != nil {
		return op, e
	}
	if op.TimeoutMinutes == 0 {
		op.TimeoutMinutes = settings.TimeoutMinutes
	}
	if op.TimeoutMinutes > settings.TimeoutMinutes {
		op.RequireReview = true
	}
	if op.TimeoutMinutes < 1 || op.TimeoutMinutes > cmmCommandMaximumMinutes {
		return op, errors.New("choose a command timeout from 1 to 1440 minutes")
	}
	if op.Command.Action == "stop" || op.Command.Action == "force-stop" {
		if op.PID <= 0 || op.PID == os.Getpid() || op.ProcessIdentity == "" || len(op.ProcessIdentity) > 256 {
			return op, errors.New("inspect and select a current application process before stopping it")
		}
		if len(op.Command.Args) != 0 {
			return op, errors.New("process stop uses an exact process identity, not command arguments")
		}
	} else if op.PID != 0 || op.ProcessIdentity != "" {
		return op, errors.New("only stop operations accept a target process")
	}
	return op, nil
}

// Caller holds sessionResetMu; the same short admission section consumes all
// Once grants only after every command/folder/process preflight has succeeded.
func (a *App) cmmCommandFoldersLocked(project, lease, generation string, op cmmHostOperation, consume bool) error {
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err := a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return err
	}
	a.computerManagementPruneLocked()
	grants, err := a.cmmFolderGrantsLocked()
	if err != nil {
		return err
	}
	type target struct {
		path  string
		write bool
	}
	targets := []target{}
	if op.Command.Action == "run" || op.Command.Action == "start" {
		targets = append(targets, target{op.Command.WorkingDirectory, false})
	}
	for _, p := range op.Command.ReadPaths {
		targets = append(targets, target{p, false})
	}
	for _, p := range op.Command.WritePaths {
		targets = append(targets, target{p, true})
	}
	used := map[string]bool{}
	for _, t := range targets {
		found := false
		for _, g := range grants {
			if !computerManagementPathContains(g.Path, t.path) || t.write && !g.Write || !t.write && !g.Read {
				continue
			}
			root, e := a.cmmOpenFileRoot(g)
			if e != nil {
				continue
			}
			e = a.cmmValidateOpenRoot(root, g)
			root.Close()
			if e != nil {
				continue
			}
			used[g.ID] = true
			found = true
			break
		}
		if !found {
			kind := "Read"
			if t.write {
				kind = "Write"
			}
			return fmt.Errorf("%s folder permission is required for %s", kind, t.path)
		}
	}
	// Explicit path arguments must be within the reviewed access scope. Opaque
	// interpreter code is separately marked sensitive and reviewed every time.
	for _, arg := range op.Command.Args {
		p, pathErr := cmmCommandPathArgument(arg)
		if pathErr != nil {
			return pathErr
		}
		if p == "" || strings.Contains(p, "://") || !agenticTokenLooksLikePath(p) {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(op.Command.WorkingDirectory, p)
		}
		p = computerManagementProtectionPath(p)
		if err := a.computerManagementCheckProtectedPath(p, false); err != nil {
			return err
		}
		covered := computerManagementPathContains(op.Command.WorkingDirectory, p)
		for _, scope := range append(append([]string{}, op.Command.ReadPaths...), op.Command.WritePaths...) {
			covered = covered || computerManagementPathContains(scope, p)
		}
		if !covered {
			return errors.New("an explicit path argument is outside the reviewed command folder scopes")
		}
	}
	if consume {
		kept := a.computerManagementState.Folders[:0]
		for _, g := range a.computerManagementState.Folders {
			if !used[g.ID] || g.Scope != "once" {
				kept = append(kept, g)
			}
		}
		a.computerManagementState.Folders = kept
	}
	return nil
}

func (a *App) cmmHostGrantLocked(project, lease, generation string, op cmmHostOperation, consume bool) (computerManagementGrant, error) {
	// The operation was normalized and fingerprinted outside the session lock.
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	a.computerManagementPruneLocked()
	if err := a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return computerManagementGrant{}, err
	}
	grants, err := a.loadComputerManagementGrants(project)
	if err != nil {
		a.computerManagementFailClosedLocked()
		return computerManagementGrant{}, err
	}
	for i, g := range a.computerManagementState.Grants {
		if g.Scope == "once" && g.HostOperation != nil && cmmHostOperationKey(*g.HostOperation) == cmmHostOperationKey(op) {
			if consume {
				a.computerManagementState.Grants = append(a.computerManagementState.Grants[:i], a.computerManagementState.Grants[i+1:]...)
			}
			return g, nil
		}
	}
	if op.RequireReview || op.Force {
		return computerManagementGrant{}, cmmErrHostApprovalRequired
	}
	key := computerManagementCommandKey(op.Command)
	sensitive := computerManagementSensitiveReason(op.Command) != ""
	for _, scope := range []string{"once", "session"} {
		for i, g := range a.computerManagementState.Grants {
			if g.HostOperation == nil && g.Scope == scope && (!sensitive || scope == "once") && computerManagementCommandKey(g.Command) == key {
				if consume && scope == "once" {
					a.computerManagementState.Grants = append(a.computerManagementState.Grants[:i], a.computerManagementState.Grants[i+1:]...)
				}
				return g, nil
			}
		}
	}
	if !sensitive {
		for _, g := range grants {
			if computerManagementCommandKey(g.Command) == key {
				return g, nil
			}
		}
	}
	return computerManagementGrant{}, cmmErrHostApprovalRequired
}
func (a *App) cmmHostReviewLocked(op cmmHostOperation) (*computerManagementReview, error) {
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	for _, r := range a.computerManagementState.Pending {
		if r.Operation != nil && cmmHostOperationKey(*r.Operation) == cmmHostOperationKey(op) && !computerManagementExpired(r.ExpiresAt, time.Now()) {
			copy := r
			return &copy, nil
		}
	}
	if len(a.computerManagementState.Pending) >= 16 {
		return nil, errors.New("close an existing command review before adding another")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	reason := computerManagementSensitiveReason(op.Command)
	scopes := []string{"once", "session", "always"}
	if reason != "" {
		scopes = []string{"once"}
	}
	r := &computerManagementReview{ID: id, Command: op.Command, Sensitive: reason != "", Reason: reason, AllowedScopes: scopes, CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano)}
	r.Operation = &op
	if op.RequireReview || op.Force {
		r.AllowedScopes = []string{"once"}
		if r.Reason == "" {
			r.Reason = "Review this exact application action, target and runtime limit before it runs."
		}
	}
	a.computerManagementState.Pending = append(a.computerManagementState.Pending, *r)
	return r, nil
}
func (a *App) cmmPrepareHostAction(ctx context.Context, project, lease, generation string, op cmmHostOperation) (cmmCommandResult, error) {
	if err := a.cmmCommandConsent(project, lease, generation); err != nil {
		return cmmCommandResult{}, err
	}
	op.RequireReview = true
	op, err := a.cmmNormalizeHostOperation(project, op)
	if err != nil {
		return cmmCommandResult{}, err
	}
	if err = ctx.Err(); err != nil {
		return cmmCommandResult{}, err
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	err = a.cmmValidateContextLocked(project, lease, generation)
	a.computerManagementMu.Unlock()
	if err != nil {
		return cmmCommandResult{}, err
	}
	r, err := a.cmmHostReviewLocked(op)
	return cmmCommandResult{Project: project, Action: op.Command.Action, Status: "approval_required", Command: op.Command, PID: op.PID, ProcessIdentity: op.ProcessIdentity, TimeoutMinutes: op.TimeoutMinutes, ApprovalRequired: true, Request: r}, err
}

func (a *App) cmmCommandSecrets(project string) ([]terminalEnvironment, []string, error) {
	cfg, err := a.loadTerminalEnvironment(project)
	if err != nil {
		return nil, nil, err
	}
	secrets := []string{}
	a.mu.RLock()
	for _, model := range a.cfg.Models {
		secrets = append(secrets, workModeDiagnosticSecretValues(model)...)
	}
	a.mu.RUnlock()
	for _, v := range cfg.Variables {
		if v.Value != "" {
			secrets = append(secrets, v.Value)
		}
	}
	return cfg.Variables, secrets, nil
}
func cmmKnownSecretValues(configured []terminalEnvironment, secrets []string) []string {
	seen := map[string]bool{}
	values := []string{}
	add := func(value string) {
		if value != "" && !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	for _, variable := range configured {
		add(variable.Value)
	}
	for _, secret := range secrets {
		add(secret)
	}
	sort.Slice(values, func(i, j int) bool {
		if len(values[i]) == len(values[j]) {
			return values[i] < values[j]
		}
		return len(values[i]) > len(values[j])
	})
	return values
}
func cmmRedactCommandText(text string, configured []terminalEnvironment, secrets []string) string {
	// One pass over original spans prevents replacements from expanding other
	// replacement markers. Reserving the marker also makes repeated audit/UI
	// redaction idempotent even for very short configured secret values.
	pairs := []string{"[REDACTED]", "[REDACTED]"}
	for _, secret := range cmmKnownSecretValues(configured, secrets) {
		pairs = append(pairs, secret, "[REDACTED]")
	}
	text = strings.NewReplacer(pairs...).Replace(text)
	return strings.ToValidUTF8(sanitizeWorkModeDiagnosticText(ModelConfig{}, text), "")
}
func cmmRedactOutputEdges(text string, configured []terminalEnvironment, secrets []string, left, right bool) string {
	leftBytes, rightBytes := 0, 0
	for _, secret := range cmmKnownSecretValues(configured, secrets) {
		for n := len(secret); n > 0; n-- {
			if left && n > leftBytes && strings.HasPrefix(text, secret[len(secret)-n:]) {
				leftBytes = n
			}
			if right && n > rightBytes && strings.HasSuffix(text, secret[:n]) {
				rightBytes = n
			}
		}
	}
	if leftBytes+rightBytes >= len(text) && len(text) > 0 && (leftBytes > 0 || rightBytes > 0) {
		return "[REDACTED]"
	}
	middle := text[leftBytes : len(text)-rightBytes]
	if leftBytes > 0 {
		middle = "[REDACTED]" + middle
	}
	if rightBytes > 0 {
		middle += "[REDACTED]"
	}
	return cmmRedactCommandText(middle, configured, secrets)
}
func cmmRedactCommand(command computerManagementCommand, configured []terminalEnvironment, secrets []string) computerManagementCommand {
	command.Args = append([]string{}, command.Args...)
	command.ReadPaths = append([]string{}, command.ReadPaths...)
	command.WritePaths = append([]string{}, command.WritePaths...)
	command.Network = append([]cmmNetworkIntent{}, command.Network...)
	clean := func(s string) string { return cmmRedactCommandText(s, configured, secrets) }
	command.Label = clean(command.Label)
	command.Executable = clean(command.Executable)
	command.WorkingDirectory = clean(command.WorkingDirectory)
	command.Args = cmmRedactCommandArguments(command.Args, configured, secrets)
	for i := range command.ReadPaths {
		command.ReadPaths[i] = clean(command.ReadPaths[i])
	}
	for i := range command.WritePaths {
		command.WritePaths[i] = clean(command.WritePaths[i])
	}
	for i := range command.Network {
		command.Network[i].Host = clean(command.Network[i].Host)
	}
	return command
}

func cmmSecretArgumentName(value string) bool {
	value = strings.ToLower(strings.TrimLeft(value, "-/"))
	value = strings.NewReplacer("-", "", "_", "", ".", "").Replace(value)
	for _, name := range []string{"password", "passwd", "pwd", "token", "apikey", "secret", "authorization", "auth", "cookie", "credential", "accesskey", "privatekey"} {
		if strings.Contains(value, name) {
			return true
		}
	}
	return false
}
func cmmCommandArgumentSecrets(args []string) []string {
	secrets := []string{}
	next := false
	for _, arg := range args {
		if next {
			if arg != "" {
				secrets = append(secrets, arg)
			}
			next = false
			continue
		}
		name, value, inline := strings.Cut(arg, "=")
		if !inline {
			if strings.HasPrefix(arg, "/") {
				name, value, inline = strings.Cut(arg, ":")
			}
		}
		if cmmSecretArgumentName(name) && (strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/")) {
			if inline {
				if value != "" {
					secrets = append(secrets, value)
				}
			} else {
				next = true
			}
		}
		if u, e := url.Parse(arg); e == nil && u.User != nil {
			if v := u.User.Username(); v != "" {
				secrets = append(secrets, v)
			}
			if v, ok := u.User.Password(); ok && v != "" {
				secrets = append(secrets, v)
			}
		}
	}
	return secrets
}
func cmmRedactCommandArguments(args []string, configured []terminalEnvironment, secrets []string) []string {
	secrets = append(append([]string{}, secrets...), cmmCommandArgumentSecrets(args)...)
	out := append([]string{}, args...)
	for i := range out {
		out[i] = cmmRedactCommandText(out[i], configured, secrets)
	}
	return out
}

func (a *App) cmmBeginHostAction(ctx context.Context, project, lease, generation string, op cmmHostOperation) (execution *cmmCommandExecution, result cmmCommandResult, returnErr error) {
	defer func() {
		if returnErr == nil {
			if result.ApprovalRequired {
				// Admission locks have been released before this outer defer.
				// Keep the waiting outcome visible in durable history as well as
				// the transient permission window; never dispatch on log failure.
				if err := a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: result.OperationID, Action: "command_review", Result: result.Status, Source: "host", Command: &op.Command, PID: op.PID}); err != nil {
					result.Warning = "The permission review was prepared, but its waiting status could not be saved to activity history. No command was started."
				}
			}
			return
		}
		configured, secrets, secretErr := a.cmmCommandSecrets(project)
		if secretErr == nil {
			secrets = append(secrets, cmmCommandArgumentSecrets(op.Command.Args)...)
			returnErr = errors.New(cmmRedactCommandText(returnErr.Error(), configured, secrets))
		} else {
			returnErr = errors.New("The host command could not be authorized; inspect Computer Management settings before trying again.")
		}
		if a.activeProject() == project {
			_ = a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "command_denied", Result: "denied", ErrorCode: "policy_or_state", Source: "host", Command: &op.Command, PID: op.PID})
		}
	}()

	if err := a.cmmCommandConsent(project, lease, generation); err != nil {
		return nil, cmmCommandResult{}, err
	}
	op, err := a.cmmNormalizeHostOperation(project, op)
	if err != nil {
		return nil, cmmCommandResult{}, err
	}
	if err = ctx.Err(); err != nil {
		return nil, cmmCommandResult{}, err
	}
	configured, secrets, err := a.cmmCommandSecrets(project)
	secrets = append(secrets, cmmCommandArgumentSecrets(op.Command.Args)...)
	if err != nil {
		return nil, cmmCommandResult{}, errors.New("command redaction settings could not be loaded")
	}
	if op.Command.Action == "stop" || op.Command.Action == "force-stop" {
		p, e := cmmInspectHostProcess(ctx, op.PID)
		if errors.Is(e, cmmErrProcessNotRunning) {
			if e = a.cmmCommandConsent(project, lease, generation); e != nil {
				return nil, cmmCommandResult{}, e
			}
			if e = a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "command_" + op.Command.Action, Result: "not_running", Source: "host", Command: &op.Command, PID: op.PID}); e != nil {
				return nil, cmmCommandResult{}, errors.New("the process was not running, but its inspection could not be recorded")
			}
			return nil, cmmCommandResult{Project: project, Action: op.Command.Action, Status: "not_running", Command: cmmRedactCommand(op.Command, configured, secrets), PID: op.PID}, nil
		}
		if e != nil {
			return nil, cmmCommandResult{}, e
		}
		if p.Identity != op.ProcessIdentity || !computerManagementPathEqual(p.Executable, op.Command.Executable) {
			return nil, cmmCommandResult{}, errors.New("the target process changed; inspect it again before stopping")
		}
	}
	id, err := newActiveSessionID()
	if err != nil {
		return nil, cmmCommandResult{}, err
	}
	result = cmmCommandResult{OperationID: id, Project: project, Action: op.Command.Action, Status: "queued", Command: cmmRedactCommand(op.Command, configured, secrets), PID: op.PID, ProcessIdentity: op.ProcessIdentity, TimeoutMinutes: op.TimeoutMinutes}
	if err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: id, Action: "command_" + op.Command.Action, Result: "requested", Source: "host", Command: &op.Command, PID: op.PID, ProcessIdentity: op.ProcessIdentity, TimeoutMinutes: op.TimeoutMinutes}); err != nil {
		return nil, result, errors.New("activity could not be recorded; the host action was not started")
	}
	a.sessionResetMu.Lock()
	defer a.sessionResetMu.Unlock()
	a.computerManagementMu.Lock()
	err = a.cmmValidateContextLocked(project, lease, generation)
	a.computerManagementMu.Unlock()
	if err != nil {
		return nil, result, err
	}
	if op.BrowserRequest && a.cmmFileWorkBusyLocked(1) {
		return nil, result, errors.New("active work started; wait for it before another host action")
	}
	a.cmmCommandMu.Lock()
	active := a.cmmCommandRuntime != nil && a.cmmCommandRuntime.Active != nil
	a.cmmCommandMu.Unlock()
	if active {
		return nil, result, errors.New("another host operation is active; wait for it or use Emergency Stop")
	}
	if err = a.cmmCommandFoldersLocked(project, lease, generation, op, false); err != nil {
		return nil, result, err
	}
	if err = a.cmmAuthorizeNetworkLocked(project, lease, generation, op.Command, false); err != nil {
		if !errors.Is(err, cmmErrNetworkApprovalRequired) {
			return nil, result, err
		}
		reviews, reviewErr := a.cmmRequestNetworkForCommandLocked(project, lease, generation, op.Command)
		if reviewErr != nil {
			return nil, result, reviewErr
		}
		result.Status = "network_approval_required"
		result.ApprovalRequired = true
		result.NetworkRequests = reviews
	}
	if _, err = a.cmmHostGrantLocked(project, lease, generation, op, false); err != nil {
		if !errors.Is(err, cmmErrHostApprovalRequired) {
			return nil, result, err
		}
		review, e := a.cmmHostReviewLocked(op)
		if e != nil {
			return nil, result, e
		}
		if result.Status != "network_approval_required" {
			result.Status = "approval_required"
		}
		result.ApprovalRequired = true
		result.Request = review
		return nil, result, nil
	}
	if result.ApprovalRequired {
		return nil, result, nil
	}
	// All independent permissions are checked before consuming any Once
	// grant. The session admission lock also serializes revocation and reset.
	if err = a.cmmAuthorizeNetworkLocked(project, lease, generation, op.Command, true); err != nil {
		return nil, result, err
	}
	if _, err = a.cmmHostGrantLocked(project, lease, generation, op, true); err != nil {
		return nil, result, err
	}
	if err = a.cmmCommandFoldersLocked(project, lease, generation, op, true); err != nil {
		return nil, result, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	execution = &cmmCommandExecution{Result: result, Context: runCtx, Operation: op, Lease: lease, Generation: generation, Cancel: cancel, Extend: make(chan time.Duration, 1), Collector: newAgenticOutputCollector(cmmCommandOutputLimit), Configured: configured, Secrets: secrets}
	a.cmmCommandMu.Lock()
	if a.cmmCommandRuntime == nil {
		a.cmmCommandRuntime = &cmmCommandRuntime{}
	}
	a.cmmCommandRuntime.Active = execution
	a.cmmCommandMu.Unlock()
	a.mu.Lock()
	a.setActiveCancelLocked("cmm-command:"+id, project, id, cancel)
	a.mu.Unlock()
	// No OS process exists until its cancel function is registered. Browser
	// callers detach only the HTTP context; Work Session/Emergency Stop still
	// cancel the registered operation through this task context.
	return execution, result, nil
}

func (a *App) cmmExecuteHostAction(ctx context.Context, project, lease, generation string, op cmmHostOperation) (cmmCommandResult, error) {
	execution, result, err := a.cmmBeginHostAction(ctx, project, lease, generation, op)
	if err != nil || execution == nil {
		return result, err
	}
	return a.cmmRunHostAction(execution), nil
}
func cmmExecutionSnapshot(execution *cmmCommandExecution) cmmCommandResult {
	result := execution.Result
	if execution.Collector != nil {
		collector := execution.Collector
		collector.mu.Lock()
		head, tail := copyAgenticSegments(collector.head), copyAgenticSegments(collector.tail)
		totals := map[string]int64{}
		for stream, total := range collector.total {
			totals[stream] = total
		}
		collector.mu.Unlock()
		heads, tails := agenticStreamBytes(head), agenticStreamBytes(tail)
		result.Output = ""
		result.OutputBytes = 0
		result.Truncated = false
		for _, stream := range []string{agenticExecutionStreamStdout, agenticExecutionStreamStderr} {
			first, last := heads[stream], tails[stream]
			omitted := totals[stream] - int64(len(first)+len(last))
			if omitted < 0 {
				omitted = 0
			}
			var value string
			if omitted == 0 {
				value = cmmRedactOutputEdges(string(append(append([]byte{}, first...), last...)), execution.Configured, execution.Secrets, false, result.Status == "running" || result.Status == "queued" || result.Status == "stopping")
			} else {
				// Redact each retained boundary before adding the omission marker;
				// otherwise a partial secret would become an interior substring.
				value = cmmRedactOutputEdges(string(first), execution.Configured, execution.Secrets, false, true) + fmt.Sprintf("\n[AgentGO omitted %d middle bytes from %s output]\n", omitted, stream) + cmmRedactOutputEdges(string(last), execution.Configured, execution.Secrets, true, result.Status == "running" || result.Status == "queued" || result.Status == "stopping")
			}
			if value != "" {
				if result.Output != "" {
					result.Output += "\n"
				}
				if stream == agenticExecutionStreamStderr {
					result.Output += "[stderr]\n"
				}
				result.Output += value
			}
			result.OutputBytes += totals[stream]
			result.Truncated = result.Truncated || omitted > 0
		}
	}
	if len(result.Output) > 256<<10 {
		value, _ := truncateAgenticHeadTailText(result.Output, 256<<10)
		result.Output = strings.ToValidUTF8(value, "")
		result.Truncated = true
	}
	return result
}
func (a *App) cmmUpdateCommand(execution *cmmCommandExecution, update func(*cmmCommandResult)) {
	a.cmmCommandMu.Lock()
	update(&execution.Result)
	a.cmmCommandMu.Unlock()
}
func (a *App) cmmFinishCommand(execution *cmmCommandExecution) cmmCommandResult {
	execution.Cancel()
	a.cmmCommandMu.Lock()
	execution.Result.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	result := cmmExecutionSnapshot(execution)
	a.cmmCommandMu.Unlock()
	result.Error = cmmRedactCommandText(result.Error, execution.Configured, execution.Secrets)
	result.Warning = cmmRedactCommandText(result.Warning, execution.Configured, execution.Secrets)
	command := execution.Operation.Command
	if err := a.cmmRecordFileAudit(result.Project, cmmFileAuditEvent{OperationID: result.OperationID, Action: "command_" + result.Action, Result: result.Status, Source: "host", Command: &command, PID: result.PID, ProcessIdentity: result.ProcessIdentity, TimeoutMinutes: result.TimeoutMinutes, ExitCode: result.ExitCode}); err != nil {
		result.Warning += " The completion could not be saved to Recent Activity; do not repeat the operation without checking its result."
	}
	if err := a.cmmRecordDiagnostic(result.Project, cmmDiagnosticEvent{OperationID: result.OperationID, Source: "host", Stage: "command_" + result.Action, Result: result.Status, Message: result.Error, Output: result.Output, Truncated: result.Truncated, Secrets: execution.Secrets}); err != nil {
		result.Warning += " Detailed diagnostics could not be saved; the command result is still available here."
	}
	a.cmmCommandMu.Lock()
	execution.Result = result
	if a.cmmCommandRuntime != nil {
		if a.cmmCommandRuntime.Active == execution {
			a.cmmCommandRuntime.Active = nil
		}
		a.cmmCommandRuntime.Results = append([]cmmCommandResult{result}, a.cmmCommandRuntime.Results...)
		if len(a.cmmCommandRuntime.Results) > 16 {
			a.cmmCommandRuntime.Results = a.cmmCommandRuntime.Results[:16]
		}
	}
	a.cmmCommandMu.Unlock()
	a.mu.Lock()
	a.clearActiveCancelLocked("cmm-command:"+result.OperationID, result.OperationID)
	a.mu.Unlock()
	return result
}
func (a *App) cmmRunHostAction(execution *cmmCommandExecution) (result cmmCommandResult) {
	defer func() { result = a.cmmFinishCommand(execution) }()
	ctx, op := execution.Context, execution.Operation
	if err := ctx.Err(); err != nil {
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
			r.Status = "cancelled"
			r.Error = "The host action was cancelled before starting."
		})
		return
	}
	// Recheck executable identity after admission and before launch. The exact
	// fingerprint approved by the user is not replaced with a caller value.
	current, err := a.normalizeComputerManagementCommand(op.Command)
	if err != nil || computerManagementCommandKey(current) != computerManagementCommandKey(op.Command) {
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
			r.Status = "blocked"
			r.Error = "The command changed after approval; review it again."
		})
		return
	}
	started := time.Now().UTC()
	deadline := started.Add(time.Duration(op.TimeoutMinutes) * time.Minute)
	a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
		r.Status = "running"
		r.StartedAt = started.Format(time.RFC3339Nano)
		if op.Command.Action == "run" {
			r.Deadline = deadline.Format(time.RFC3339Nano)
		}
	})
	switch op.Command.Action {
	case "start":
		process, e := cmmStartIndependentWithEnvironment(ctx, op.Command, sanitizedTerminalEnvironment(os.Environ(), execution.Configured))
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
			if e != nil {
				r.Status = "failed"
				r.Error = e.Error()
				return
			}
			r.Status = "started"
			r.PID = process.PID
			r.ProcessIdentity = process.Identity
			r.Warning = "Application launch confirmed. It runs independently; this does not verify application readiness."
		})
		return
	case "stop", "force-stop":
		status, e := cmmStopIndependent(ctx, cmmProcessInfo{PID: op.PID, Identity: op.ProcessIdentity, Executable: op.Command.Executable}, op.Force)
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
			r.Status = status
			if e != nil {
				r.Status = "failed"
				r.Error = e.Error()
			}
			if status == "graceful_unavailable" || status == "still_running" {
				r.Warning = "The application is still running. Force stop requires a separate fresh approval and may lose unsaved work."
			}
		})
		return
	}
	cmd := exec.Command(op.Command.Executable, op.Command.Args...)
	cmd.Dir = op.Command.WorkingDirectory
	cmd.Env = sanitizedTerminalEnvironment(os.Environ(), execution.Configured)
	cmd.Stdout = execution.Collector.writer(agenticExecutionStreamStdout)
	cmd.Stderr = execution.Collector.writer(agenticExecutionStreamStderr)
	// Bound pipe drains if a child holds output handles after its parent exits.
	cmd.WaitDelay = 2 * time.Second
	controller, err := newAgenticProcessController(cmd)
	if err != nil {
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) { r.Status = "start_error"; r.Error = err.Error() })
		return
	}
	defer controller.Close()
	if err = cmmPrepareForegroundCommand(cmd); err != nil {
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) { r.Status = "start_error"; r.Error = err.Error() })
		return
	}
	if err = ctx.Err(); err != nil {
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) { r.Status = "cancelled" })
		return
	}
	if err = cmd.Start(); err != nil {
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) { r.Status = "start_error"; r.Error = err.Error() })
		return
	}
	if err = controller.AfterStart(cmd); err != nil {
		controller.Force(cmd)
		_ = cmd.Wait()
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
			r.Status = "start_error"
			r.Error = "Could not attach foreground process containment: " + err.Error()
		})
		return
	}
	if err = ctx.Err(); err == nil {
		err = cmmResumeForegroundCommand(cmd)
	}
	if err != nil {
		controller.Force(cmd)
		_ = cmd.Wait()
		a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
			r.Status = "start_error"
			r.Error = "Could not safely resume the foreground command: " + err.Error()
		})
		return
	}
	a.cmmUpdateCommand(execution, func(r *cmmCommandResult) { r.PID = cmd.Process.Pid })
	done := make(chan error, 1)
	go func() { done <- cmmWaitForegroundCommand(cmd) }()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	var waitErr, stopErr error
	status := "completed"
waiting:
	for {
		select {
		case waitErr = <-done:
			break waiting
		case <-execution.Extend:
			a.cmmCommandMu.Lock()
			deadline, _ = time.Parse(time.RFC3339Nano, execution.Result.Deadline)
			a.cmmCommandMu.Unlock()
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(time.Until(deadline))
		case <-ctx.Done():
			status = "cancelled"
			a.cmmUpdateCommand(execution, func(r *cmmCommandResult) { r.Status = "stopping" })
			waitErr, stopErr = cmmStopForegroundCommand(controller, cmd, done, 2*time.Second)
			break waiting
		case <-timer.C:
			// A user-approved extension and the old timer may become ready
			// together. The committed deadline is authoritative.
			a.cmmCommandMu.Lock()
			deadline, _ = time.Parse(time.RFC3339Nano, execution.Result.Deadline)
			if time.Now().Before(deadline) {
				a.cmmCommandMu.Unlock()
				timer.Reset(time.Until(deadline))
				continue
			}
			execution.Result.Status = "stopping"
			a.cmmCommandMu.Unlock()
			status = "timed_out"
			waitErr, stopErr = cmmStopForegroundCommand(controller, cmd, done, 2*time.Second)
			break waiting
		}
	}
	a.cmmUpdateCommand(execution, func(r *cmmCommandResult) {
		r.Status = status
		code := 0
		if waitErr != nil {
			code = -1
			var exit *exec.ExitError
			if errors.As(waitErr, &exit) {
				code = exit.ExitCode()
			}
			if status == "completed" {
				r.Status = "failed"
				r.Error = waitErr.Error()
			}
		}
		r.ExitCode = &code
		if status == "timed_out" {
			r.Error = "The approved command runtime limit was reached; its foreground process tree was stopped."
		}
		if status == "cancelled" {
			r.Error = "The foreground command was cancelled; independently launched applications were left running."
		}
		if stopErr != nil {
			r.Status = "stop_unconfirmed"
			r.Error = "The command was asked to stop, but termination could not be confirmed. Inspect its current process before another action."
			r.Warning = stopErr.Error()
		}
	})
	return
}

func (a *App) cmmHostContext(project, lease, generation string) (cmmHostResponse, error) {
	if err := a.cmmCommandConsent(project, lease, generation); err != nil {
		return cmmHostResponse{}, err
	}
	settings, err := a.cmmLoadCommandSettings(project)
	if err != nil {
		return cmmHostResponse{}, err
	}
	response := cmmHostResponse{OK: true, Project: project, Generation: generation, Settings: settings, Results: []cmmCommandResult{}}
	a.cmmCommandMu.Lock()
	if runtime := a.cmmCommandRuntime; runtime != nil {
		if e := runtime.Active; e != nil && e.Result.Project == project && e.Lease == lease && e.Generation == generation {
			value := cmmExecutionSnapshot(e)
			response.Active = &value
		}
		for _, result := range runtime.Results {
			if result.Project == project {
				response.Results = append(response.Results, result)
			}
		}
	}
	a.cmmCommandMu.Unlock()
	if err := a.cmmCommandConsent(project, lease, generation); err != nil {
		return cmmHostResponse{}, err
	}
	return response, nil
}
func (a *App) cmmHostCommandContext(project, lease, generation string) (cmmHostResponse, error) {
	return a.cmmHostContext(project, lease, generation)
}
func (a *App) cmmProcessInspection(ctx context.Context, project, lease, generation, filter string, pid int) (cmmProcessInspectionResult, error) {
	response := cmmProcessInspectionResult{OK: true}
	if len(filter) > 200 || pid < 0 {
		return response, errors.New("use a process name filter of at most 200 characters or a positive PID")
	}
	if err := a.cmmCommandConsent(project, lease, generation); err != nil {
		return response, err
	}
	configured, secrets, err := a.cmmCommandSecrets(project)
	if err != nil {
		return response, err
	}
	if pid > 0 {
		p, e := cmmInspectHostProcess(ctx, pid)
		if e != nil {
			return response, e
		}
		response.Process = &p
	} else {
		response.Processes, response.Truncated, err = cmmListHostProcesses(ctx, filter, 200)
		if err != nil {
			return response, err
		}
	}
	clean := func(p *cmmProcessInfo) {
		p.Name = cmmRedactCommandText(p.Name, configured, secrets)
		p.Executable = cmmRedactCommandText(p.Executable, configured, secrets)
	}
	if response.Process != nil {
		clean(response.Process)
	}
	for i := range response.Processes {
		clean(&response.Processes[i])
	}
	if err = a.cmmCommandConsent(project, lease, generation); err != nil {
		return cmmProcessInspectionResult{}, err
	}
	if err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "process_inspection", Result: "completed", Source: "host", PID: pid}); err != nil {
		return cmmProcessInspectionResult{}, errors.New("process inspection could not be recorded")
	}
	return response, nil
}

func (a *App) handleComputerManagementHost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req cmmHostRequest
	if r.Method == http.MethodPost {
		if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			http.Error(w, "Host operations require JSON", 415)
			return
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		d.DisallowUnknownFields()
		var extra any
		if d.Decode(&req) != nil || d.Decode(&extra) != io.EOF {
			http.Error(w, "Invalid host operation request", 400)
			return
		}
	} else {
		req.Project = r.URL.Query().Get("project")
		req.Generation = r.URL.Query().Get("generation")
	}
	a.sessionResetMu.Lock()
	project, lease, ok := a.computerManagementRequestContext(w, r)
	if !ok {
		a.sessionResetMu.Unlock()
		return
	}
	a.computerManagementMu.Lock()
	err := a.cmmValidateContextLocked(project, lease, req.Generation)
	a.computerManagementMu.Unlock()
	if req.Project != project || err != nil {
		a.sessionResetMu.Unlock()
		http.Error(w, "The project, Work Session or Computer Management consent changed", 409)
		return
	}
	if r.Method == http.MethodPost && (req.Action == "execute" || req.Action == "timeout" || req.Action == "settings") && a.cmmFileWorkBusyLocked(1) {
		a.sessionResetMu.Unlock()
		http.Error(w, "Pause or finish active work before starting another host action or changing settings", 409)
		return
	}
	if req.Action == "extend" {
		if req.Minutes < 1 || req.Minutes > cmmCommandMaximumMinutes {
			a.sessionResetMu.Unlock()
			http.Error(w, "Choose an extension of 1 to 1440 minutes", 400)
			return
		}
		a.cmmCommandMu.Lock()
		runtime := a.cmmCommandRuntime
		if runtime == nil || runtime.Active == nil || runtime.Active.Result.OperationID != req.OperationID || runtime.Active.Result.Project != project || runtime.Active.Lease != lease || runtime.Active.Generation != req.Generation || runtime.Active.Result.Action != "run" || runtime.Active.Result.Status != "running" || runtime.Active.Result.TimeoutMinutes+req.Minutes > cmmCommandMaximumMinutes {
			a.cmmCommandMu.Unlock()
			a.sessionResetMu.Unlock()
			http.Error(w, "This command is no longer running or the total limit would exceed 24 hours", 409)
			return
		}
		execution := runtime.Active
		approvedDeadline, parseErr := time.Parse(time.RFC3339Nano, execution.Result.Deadline)
		if parseErr != nil || !time.Now().Before(approvedDeadline) {
			a.cmmCommandMu.Unlock()
			a.sessionResetMu.Unlock()
			http.Error(w, "The command runtime limit has already expired", 409)
			return
		}
		if execution.PendingExtension {
			a.cmmCommandMu.Unlock()
			a.sessionResetMu.Unlock()
			http.Error(w, "a runtime extension is already pending", 409)
			return
		}
		execution.PendingExtension = true
		execution.Result.TimeoutMinutes += req.Minutes // reserve before releasing the lock
		a.cmmCommandMu.Unlock()
		a.sessionResetMu.Unlock()
		auditErr := a.cmmRecordFileAudit(project, cmmFileAuditEvent{OperationID: req.OperationID, Action: "command_extend", Result: "requested", Source: "user", TimeoutMinutes: req.Minutes})
		a.sessionResetMu.Lock()
		a.computerManagementMu.Lock()
		err = a.cmmValidateContextLocked(project, lease, req.Generation)
		a.computerManagementMu.Unlock()
		a.cmmCommandMu.Lock()
		if auditErr != nil {
			err = errors.New("the runtime extension could not be recorded")
		}
		if err == nil && (a.cmmCommandRuntime == nil || a.cmmCommandRuntime.Active != execution || execution.Result.Status != "running" || execution.Context.Err() != nil) {
			err = errors.New("the command ended before the runtime extension could be applied")
		}
		if err == nil {
			currentDeadline, parseErr := time.Parse(time.RFC3339Nano, execution.Result.Deadline)
			if parseErr != nil || !time.Now().Before(currentDeadline) {
				err = errors.New("the runtime limit expired before the extension was committed")
			} else {
				execution.Result.Deadline = currentDeadline.Add(time.Duration(req.Minutes) * time.Minute).Format(time.RFC3339Nano)
				select {
				case execution.Extend <- time.Duration(req.Minutes) * time.Minute:
				default:
				} // wakeups coalesce; deadline never does
			}
		}
		if err != nil {
			execution.Result.TimeoutMinutes -= req.Minutes
		}
		execution.PendingExtension = false
		a.cmmCommandMu.Unlock()
		a.sessionResetMu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	// No filesystem/process wait runs under the session admission lock.
	a.sessionResetMu.Unlock()
	if r.Method == http.MethodGet {
		state, e := a.cmmHostContext(project, lease, req.Generation)
		if e != nil {
			http.Error(w, e.Error(), 409)
			return
		}
		writeJSON(w, 200, state)
		return
	}
	switch req.Action {
	case "processes", "inspect":
		pid := 0
		if req.Action == "inspect" {
			pid = req.PID
			if pid <= 0 {
				http.Error(w, "Select a current process", 400)
				return
			}
		}
		response, e := a.cmmProcessInspection(r.Context(), project, lease, req.Generation, req.Filter, pid)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		writeJSON(w, 200, response)
	case "timeout", "settings":
		a.sessionResetMu.Lock()
		a.computerManagementMu.Lock()
		err = a.cmmValidateContextLocked(project, lease, req.Generation)
		a.computerManagementMu.Unlock()
		if err == nil && !a.cmmFileWorkBusyLocked(1) {
			err = a.cmmSaveCommandSettings(project, req.TimeoutMinutes)
		} else if err == nil {
			err = errors.New("active work started; change the timeout after it finishes")
		}
		a.sessionResetMu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "settings": cmmCommandSettings{TimeoutMinutes: req.TimeoutMinutes}})
	case "execute":
		// This user action outlives an HTTP/browser disconnect, but remains a
		// registered cancellable foreground task until its result is recorded.
		req.Operation.BrowserRequest = true
		execution, result, e := a.cmmBeginHostAction(context.Background(), project, lease, req.Generation, req.Operation)
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		if execution != nil {
			go a.cmmRunHostAction(execution)
		}
		writeJSON(w, 200, map[string]any{"ok": true, "result": result})
	default:
		http.Error(w, "Unknown host operation action", 400)
	}
}
