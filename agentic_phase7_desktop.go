package main

// Phase 7: Windows desktop instruction protocol and deterministic execution.
// AgentGO, not the Builder or the browser, owns the execution cursor and
// enforces project permission, interactive-session and timeout boundaries.
// Phase 8 integrates the local read-only Observer decision service.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// This is the same protocol for Windows and potential future host engines.
// Coordinates are virtual-desktop pixels (including negative positions) or
// normalized 0–1000. They never come from a screenshot's packet index.
type phase7DesktopInstruction struct {
	Instruction          string `json:"instruction"`
	Monitor              int    `json:"monitor,omitempty"`
	ToMonitor            int    `json:"to_monitor,omitempty"`
	RegionWidth          int    `json:"region_width,omitempty"`
	RegionHeight         int    `json:"region_height,omitempty"`
	Zoom                 int    `json:"zoom,omitempty"`
	PlainScreenshot      bool   `json:"plain_screenshot,omitempty"`
	InspectAccessibility bool   `json:"inspect_accessibility,omitempty"`
	WindowWidth          int    `json:"window_width,omitempty"`
	WindowHeight         int    `json:"window_height,omitempty"`
	X                    int    `json:"x"`
	Y                    int    `json:"y"`
	ToX                  int    `json:"to_x"`
	ToY                  int    `json:"to_y"`
	Coordinates          string `json:"coordinates"` // pixels | normalized
	Text                 string `json:"text"`
	Keys                 string `json:"keys"`
	Direction            string `json:"direction"`
	Amount               int    `json:"amount"`
	DurationMS           int    `json:"duration_ms"`
	WindowTitle          string `json:"window_title"`
	WindowAction         string `json:"window_action"`
	Reason               string `json:"reason"`
	Expected             string `json:"expected"`
}
type phase7DesktopSequence struct {
	Objective    string                     `json:"objective"`
	LayoutID     string                     `json:"layout_id"`
	Instructions []phase7DesktopInstruction `json:"instructions"`
}
type phase7ScreenLayout struct {
	Left         int             `json:"left"`
	Top          int             `json:"top"`
	Width        int             `json:"width"`
	Height       int             `json:"height"`
	MonitorCount int             `json:"monitor_count"`
	Monitors     []phase9Monitor `json:"monitors,omitempty"`
	LayoutID     string          `json:"layout_id"`
}
type phase7ActionRecord struct {
	Index            int    `json:"index"`
	Action           string `json:"action"`
	Reason           string `json:"reason,omitempty"`
	Expected         string `json:"expected,omitempty"`
	Status           string `json:"status"`
	DurationMS       int64  `json:"duration_ms"`
	Message          string `json:"message,omitempty"`
	Attempted        bool   `json:"attempted"`
	ObserverDecision string `json:"observer_decision,omitempty"`
	ObserverChecks   int    `json:"observer_checks,omitempty"`
}
type phase7DesktopState struct {
	Viewport            *phase9Viewport      `json:"screenshot_viewport,omitempty"`
	DesktopEvidence     *phase9Evidence      `json:"desktop_evidence,omitempty"`
	SequenceID          string               `json:"sequence_id,omitempty"`
	LastCompleted       int                  `json:"last_completed"`
	Attempted           int                  `json:"attempted"`
	ObserverStage       string               `json:"observer_stage,omitempty"`
	ObserverDecision    string               `json:"observer_decision,omitempty"`
	ObserverReason      string               `json:"observer_reason,omitempty"`
	ObserverChecks      int                  `json:"observer_checks,omitempty"`
	ObserverTotalChecks int                  `json:"observer_total_checks,omitempty"`
	Observations        []phase8CheckRecord  `json:"observations,omitempty"`
	Project             string               `json:"project"`
	TaskID              string               `json:"task_id"`
	Objective           string               `json:"objective"`
	Status              string               `json:"status"`
	LayoutID            string               `json:"layout_id"`
	Layout              phase7ScreenLayout   `json:"layout"`
	Step                int                  `json:"step"`
	Total               int                  `json:"total"`
	StartedAt           string               `json:"started_at"`
	UpdatedAt           string               `json:"updated_at"`
	Error               string               `json:"error,omitempty"`
	Events              []phase7ActionRecord `json:"events,omitempty"`
}

func phase7LayoutID(g phase7ScreenLayout) string {
	// Include monitor identities, arrangement and scaling, not merely bounding dimensions.
	g.LayoutID = ""
	b, _ := json.Marshal(g)
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:12])
}
func phase7CleanSequence(s phase7DesktopSequence) (phase7DesktopSequence, error) {
	s.Objective = strings.TrimSpace(s.Objective)
	if len(s.Objective) == 0 || len(s.Objective) > 1500 {
		return s, errors.New("desktop objective must contain 1–1500 characters")
	}
	if len(s.Instructions) < 1 || len(s.Instructions) > 64 {
		return s, errors.New("desktop sequence requires 1–64 instructions")
	}
	if s.LayoutID == "auto" {
		if len(s.Instructions) != 1 || (s.Instructions[0].Instruction != "screenshot" && s.Instructions[0].Instruction != "verify") {
			return s, errors.New("layout_id=auto is only available for a single read-only screenshot/verify action")
		}
	} else if len(s.LayoutID) != 24 {
		return s, errors.New("desktop sequence must carry a current 24-character layout_id from AgentGO, or auto for one read-only screenshot")
	}
	if s.LayoutID != "auto" {
		if _, err := hex.DecodeString(s.LayoutID); err != nil {
			return s, errors.New("layout_id must be a hexadecimal AgentGO display fingerprint")
		}
	}
	for i := range s.Instructions {
		a := &s.Instructions[i]
		a.Instruction = strings.ToLower(strings.TrimSpace(a.Instruction))
		a.Coordinates = strings.ToLower(strings.TrimSpace(a.Coordinates))
		a.Reason = strings.TrimSpace(a.Reason)
		a.Expected = strings.TrimSpace(a.Expected)
		if a.Monitor < 0 || a.Monitor > 32 || a.ToMonitor < 0 || a.ToMonitor > 32 {
			return s, fmt.Errorf("instruction %d monitor out of range", i+1)
		}
		if a.Monitor != 0 {
			switch a.Instruction {
			case "move", "click", "rclick", "dclick", "hold", "drag", "screenshot":
			default:
				return s, errors.New("monitor applies only to coordinate actions or read-only screenshots")
			}
		}
		if a.ToMonitor != 0 && a.Instruction != "drag" {
			return s, errors.New("to_monitor applies only to drag")
		}
		if a.RegionWidth != 0 || a.RegionHeight != 0 || a.Zoom != 0 || a.PlainScreenshot || a.InspectAccessibility {
			if s.LayoutID != "auto" || a.Instruction != "screenshot" {
				return s, errors.New("region, zoom, plain screenshot and accessibility inspection require one read-only auto screenshot")
			}
		}
		if a.Instruction == "screenshot" && a.Monitor != 0 && s.LayoutID != "auto" {
			return s, errors.New("individual monitor screenshots require one read-only auto screenshot")
		}
		if a.WindowWidth != 0 || a.WindowHeight != 0 {
			if a.Instruction != "window" || !strings.EqualFold(a.WindowAction, "resize") {
				return s, errors.New("window dimensions apply only to window resize")
			}
		}
		if len(a.Reason) == 0 || len(a.Reason) > 350 || len(a.Expected) > 350 {
			return s, fmt.Errorf("instruction %d requires a concise reason and expected result", i+1)
		}
		if a.DurationMS < 0 || a.DurationMS > 10000 {
			return s, fmt.Errorf("instruction %d duration must be 0–10000 ms", i+1)
		}
		if len(a.Text) > 2000 || len(a.Keys) > 100 || len(a.WindowTitle) > 200 {
			return s, fmt.Errorf("instruction %d exceeds input length limit", i+1)
		}
		if a.Coordinates == "" {
			a.Coordinates = "pixels"
		}
		if a.Coordinates != "pixels" && a.Coordinates != "normalized" {
			return s, fmt.Errorf("instruction %d coordinate mode invalid", i+1)
		}
		switch a.Instruction {
		case "move", "click", "rclick", "dclick", "hold", "release", "drag", "scroll", "kb", "type", "wait", "verify", "screenshot", "window":
		default:
			return s, fmt.Errorf("unsupported desktop instruction %q", a.Instruction)
		}
		if a.Coordinates == "normalized" && (a.X < 0 || a.X > 1000 || a.Y < 0 || a.Y > 1000 || a.ToX < 0 || a.ToX > 1000 || a.ToY < 0 || a.ToY > 1000) {
			return s, fmt.Errorf("normalized coordinates out of range at instruction %d", i+1)
		}
		if a.Instruction == "type" && len(a.Text) == 0 {
			return s, fmt.Errorf("instruction %d requires text", i+1)
		}
		if a.Instruction == "kb" && a.Keys == "" {
			return s, fmt.Errorf("instruction %d requires keys", i+1)
		}
		if a.Instruction == "window" && (a.WindowTitle == "" || a.WindowAction == "") {
			return s, fmt.Errorf("instruction %d requires window title and operation", i+1)
		}
		if a.Instruction == "wait" && a.DurationMS == 0 {
			a.DurationMS = 1000
		}
	}
	return s, nil
}
func phase7ValidateAgainstLayout(sequence phase7DesktopSequence, g phase7ScreenLayout) error {
	for i, step := range sequence.Instructions {
		switch step.Instruction {
		case "move", "click", "rclick", "dclick", "hold", "drag":
			if _, _, err := phase7PixelPoint(step, g, false); err != nil {
				return fmt.Errorf("instruction %d: %w", i+1, err)
			}
			if step.Instruction == "drag" {
				if _, _, err := phase7PixelPoint(step, g, true); err != nil {
					return fmt.Errorf("instruction %d: %w", i+1, err)
				}
			}
		case "screenshot":
			if sequence.LayoutID == "auto" {
				if _, e := phase9View(g, step); e != nil {
					return fmt.Errorf("instruction %d: %w", i+1, e)
				}
			}
		case "scroll":
			if step.Amount < -20 || step.Amount > 20 {
				return fmt.Errorf("instruction %d: scroll exceeds 20 steps", i+1)
			}
		case "window":
			switch strings.ToLower(step.WindowAction) {
			case "resize":
				if step.Coordinates != "pixels" || step.Monitor != 0 || step.WindowWidth < 100 || step.WindowHeight < 100 || step.WindowWidth > phase9MaxDimension || step.WindowHeight > phase9MaxDimension {
					return fmt.Errorf("instruction %d: resize requires virtual-pixel x/y and width/height of at least 100", i+1)
				}
				if _, _, e := phase7PixelPoint(step, g, false); e != nil {
					return fmt.Errorf("instruction %d: %w", i+1, e)
				}
				if !phase9OnDisplay(g, step.X+step.WindowWidth-1, step.Y+step.WindowHeight-1) {
					return fmt.Errorf("instruction %d: resized window must fit on current displays", i+1)
				}
			case "focus", "minimize", "maximize", "restore", "close":
			default:
				return fmt.Errorf("instruction %d: unsupported window operation", i+1)
			}
		}
	}
	return nil
}

func phase7PixelPoint(a phase7DesktopInstruction, g phase7ScreenLayout, to bool) (int, int, error) {
	x, y, id := a.X, a.Y, a.Monitor
	if to {
		x, y = a.ToX, a.ToY
		if a.ToMonitor != 0 {
			id = a.ToMonitor
		}
	}
	r, err := phase9MonitorRect(g, id)
	if err != nil {
		return 0, 0, err
	}
	if a.Coordinates == "normalized" {
		if x < 0 || x > 1000 || y < 0 || y > 1000 {
			return 0, 0, errors.New("normalized coordinates outside 0–1000")
		}
		x = r.Min.X + x*(r.Dx()-1)/1000
		y = r.Min.Y + y*(r.Dy()-1)/1000
	} else if id != 0 {
		if x < 0 || x >= r.Dx() || y < 0 || y >= r.Dy() {
			return 0, 0, errors.New("coordinates outside selected monitor")
		}
		x += r.Min.X
		y += r.Min.Y
	}
	if !image.Pt(x, y).In(r) || !phase9OnDisplay(g, x, y) {
		return 0, 0, errors.New("desktop coordinates fall outside an active display (including monitor gaps)")
	}
	return x, y, nil
}
func phase7GridPNG(raw []byte) ([]byte, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	v := phase9Viewport{Width: cfg.Width, Height: cfg.Height, Zoom: 1, ImageWidth: cfg.Width, ImageHeight: cfg.Height, Grid: true}
	return phase9PrepareScreenshot(context.Background(), raw, v)
}
func (a *App) phase7DesktopStatePath(project string) (string, error) {
	dir, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(dir, "desktop-sequence.json")
}
func (a *App) phase7SaveState(s phase7DesktopState) {
	p, err := a.phase7DesktopStatePath(s.Project)
	if err != nil {
		return
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	if err = atomicWriteFile(p, append(b, '\n'), 0600); err != nil {
		a.logf("system", "error", "Could not persist desktop execution state: %v", err)
	}
}
func (a *App) phase7StateSnapshot(project string) phase7DesktopState {
	a.phase7DesktopMu.Lock()
	s := a.phase7DesktopState
	a.phase7DesktopMu.Unlock()
	if s.Project == project {
		return s
	}
	p, err := a.phase7DesktopStatePath(project)
	if err != nil {
		return phase7DesktopState{Project: project, Status: "idle"}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return phase7DesktopState{Project: project, Status: "idle"}
	}
	if json.Unmarshal(b, &s) != nil {
		return phase7DesktopState{Project: project, Status: "unavailable"}
	}
	if s.Status == "running" || s.Status == "starting" || s.Status == "observing" || s.Status == "executing" || s.Status == "waiting" {
		s.Status = "interrupted"
		s.Error = "AgentGO restarted; desktop actions are never automatically replayed"
		a.phase7SaveState(s)
	}
	return s
}
func phase7ShortRecord(a phase7DesktopInstruction, i int, status string, elapsed time.Duration, msg string) phase7ActionRecord {
	// Never persist keystrokes, typed text, or screenshots in public status.
	return phase7ActionRecord{Index: i, Action: a.Instruction, Reason: a.Reason, Expected: a.Expected, Status: status, DurationMS: elapsed.Milliseconds(), Message: phase2CleanText(msg, 250)}
}
func (a *App) phase7SetState(s phase7DesktopState) {
	s.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	a.phase7DesktopMu.Lock()
	a.phase7DesktopState = phase8CopyState(s)
	a.phase7DesktopMu.Unlock()
	a.phase7SaveState(s)
}
func (a *App) phase7RunDesktopSequence(ctx context.Context, project, taskID, sessionID string, sequence phase7DesktopSequence) (phase7DesktopState, []byte, error) {
	settings, err := a.loadAgenticPhase2Settings(project)
	if err != nil {
		return phase7DesktopState{}, nil, err
	}
	if !settings.DesktopVision {
		return phase7DesktopState{}, nil, errors.New("desktop vision disabled for this project")
	}
	sequence, err = phase7CleanSequence(sequence)
	if err != nil {
		return phase7DesktopState{}, nil, err
	}
	readOnly := sequence.LayoutID == "auto"
	if !readOnly {
		if !settings.DesktopControl {
			return phase7DesktopState{}, nil, errors.New("desktop control disabled for this project")
		}
		if err = a.phase7RequireVisionModel(ctx, project, settings); err != nil {
			return phase7DesktopState{}, nil, err
		}
	}
	g, err := phase7DesktopGeometry()
	if err != nil {
		return phase7DesktopState{}, nil, err
	}
	if !readOnly && sequence.LayoutID != g.LayoutID {
		return phase7DesktopState{}, nil, errors.New("desktop layout changed or layout_id is stale; request a new screenshot and coordinates")
	}
	if err = phase7ValidateAgainstLayout(sequence, g); err != nil {
		return phase7DesktopState{}, nil, err
	}
	timeout := time.Duration(settings.DesktopTimeoutMinutes) * time.Minute
	if timeout < time.Minute || timeout > 180*time.Minute {
		timeout = 30 * time.Minute
	}
	session := a.persistentAgenticSnapshot()
	if session.SessionID != sessionID || session.Project != project {
		return phase7DesktopState{}, nil, errors.New("desktop supervision requires the current persistent Agentic session")
	}
	if !readOnly && (strings.TrimSpace(session.DesktopOriginalObjective) == "" || len(session.DesktopOriginalObjective) > phase8MaxObjectiveBytes || len(session.DesktopUserInstruction) > phase8MaxObjectiveBytes) {
		return phase7DesktopState{}, nil, errors.New("desktop supervision requires an original user objective within the supported size limit; start a new task with a concise objective")
	}
	var model ModelConfig
	if !readOnly {
		settings, err = a.phase2CalibrationAvailability(project)
		if err != nil {
			return phase7DesktopState{}, nil, err
		}
		model, err = a.phase8ObserverModel(ctx, project, settings)
		if err != nil {
			return phase7DesktopState{}, nil, err
		}
	}
	sequenceID, err := newActiveSessionID()
	if err != nil {
		return phase7DesktopState{}, nil, err
	}
	a.phase7DesktopMu.Lock()
	if a.phase7DesktopRunning {
		a.phase7DesktopMu.Unlock()
		return phase7DesktopState{}, nil, errors.New("another desktop sequence is already active")
	}
	taskCtx, cancel := context.WithCancel(ctx)
	a.phase7DesktopRunning = true
	a.phase7DesktopControlActive = !readOnly
	a.phase7DesktopInputAllowed = false
	a.phase7DesktopState = phase7DesktopState{Project: project, TaskID: taskID, Status: "starting", Objective: sequence.Objective, Total: len(sequence.Instructions), LayoutID: g.LayoutID, Layout: g}
	a.phase7DesktopCancel = cancel
	a.phase7DesktopMu.Unlock()
	defer func() {
		cancel()
		a.phase7DesktopMu.Lock()
		a.phase7DesktopRunning = false
		a.phase7DesktopControlActive = false
		a.phase7DesktopInputAllowed = false
		a.phase7DesktopCancel = nil
		a.phase7DesktopMu.Unlock()
	}()
	s := phase7DesktopState{Project: project, TaskID: taskID, SequenceID: sequenceID, Objective: sequence.Objective, Status: "running", LayoutID: g.LayoutID, Layout: g, Total: len(sequence.Instructions), StartedAt: time.Now().UTC().Format(time.RFC3339), Events: []phase7ActionRecord{}}
	if !readOnly {
		if err = a.phase8SaveDesktopPlan(project, sessionID, taskID, sequenceID, sequence); err != nil {
			s.Status = "interrupted"
			s.Error = "Could not save private desktop recovery plan; no input executed"
			a.phase7SetState(s)
			return s, nil, err
		}
	}
	a.phase7SetState(s)
	// Capture full virtual desktop for supervision; explicit read-only requests
	// can select a monitor or region and magnification without any input.
	view, viewErr := phase9FullView(g)
	if readOnly && sequence.Instructions[0].Instruction == "screenshot" {
		view, viewErr = phase9View(g, sequence.Instructions[0])
	}
	if viewErr != nil {
		s.Status = "interrupted"
		s.Error = viewErr.Error()
		a.phase7SetState(s)
		return s, nil, viewErr
	}
	var reviewed *phase9Evidence
	var captureEvidence *phase9Evidence
	var priorTarget *phase9Window
	ops := phase8DesktopOps{
		log: func(event any) error { return a.phase8AppendDesktopLog(project, taskID, sequenceID, event) },
		guard: func(c context.Context) error {
			return a.phase8DesktopGuard(c, project, sessionID, g, readOnly, settings)
		},
		capture: func(c context.Context) ([]byte, error) {
			step := phase7DesktopInstruction{Instruction: "screenshot"}
			inspect := readOnly && sequence.Instructions[0].InspectAccessibility
			ev, e := phase9CollectEvidence(c, g, step, readOnly, inspect)
			if e != nil {
				return nil, e
			}
			if e = phase9CheckSecurity(ev); e != nil {
				return nil, e
			}
			img, e := phase9CaptureViewport(c, g, view)
			if e != nil {
				return nil, e
			}
			after, e := phase9CollectEvidence(c, g, step, false, false)
			if e != nil {
				return nil, e
			}
			if e = phase9CheckSecurity(after); e != nil {
				return nil, e
			}
			if e = phase9ConfirmObservation(ev, after); e != nil {
				return nil, e
			}
			ev.PriorTarget = phase9TrackPriorTarget(c, priorTarget)
			captureEvidence = &ev
			return img, nil
		},
		evidence: func(c context.Context, step phase7DesktopInstruction, stage string, checks int) (phase9Evidence, error) {
			// UIA is read-only and bounded. On repeated WAITs, omit the extra
			// UIA process unless the next action needs a new BEFORE review.
			inspect := checks == 0 && (step.Instruction == "click" || step.Instruction == "rclick" || step.Instruction == "dclick" || step.Instruction == "type" || step.Instruction == "kb" || step.Instruction == "verify" || step.Instruction == "window")
			if stage != "BEFORE" {
				step = phase7DesktopInstruction{Instruction: "screenshot"}
			}
			ev, err := phase9CollectEvidence(c, g, step, false, inspect)
			if err == nil {
				err = phase9CheckSecurity(ev)
			}
			if err == nil {
				if stage == "BEFORE" {
					copy := ev
					reviewed = &copy
					priorTarget = ev.Target
				} else {
					ev.PriorTarget = phase9TrackPriorTarget(c, priorTarget)
				}
			}
			return ev, err
		},
		confirm: func(c context.Context, step phase7DesktopInstruction, stage string, before phase9Evidence) error {
			if stage != "BEFORE" {
				step = phase7DesktopInstruction{Instruction: "screenshot"}
			}
			now, e := phase9CollectEvidence(c, g, step, false, false)
			if e != nil {
				return e
			}
			if stage == "BEFORE" {
				return phase9CompareEvidence(before, now, step)
			}
			return phase9ConfirmObservation(before, now)
		},
		observe: func(c context.Context, e phase8ObserverContext, screen []byte) (phase8ObserverDecision, error) {
			return a.phase8CallLocalObserver(c, model, settings, e, screen)
		},
		apply: func(c context.Context, step phase7DesktopInstruction) error {
			if readOnly {
				return errors.New("read-only desktop sequence cannot dispatch input")
			}
			if phase9IsGuarded(step) {
				before := reviewed
				// Native window commands may skip AI when deterministic; still
				// bind dispatch to a fresh actual window identity.
				if !phase8NeedsBefore(step, false) {
					ev, e := phase9CollectEvidence(c, g, step, false, false)
					if e != nil {
						return e
					}
					before = &ev
				}
				if before == nil {
					return errors.New("no current pre-action window evidence")
				}
				priorTarget = before.Target
				check := func(c context.Context, subsequent bool) error {
					if subsequent {
						if err := c.Err(); err != nil {
							return err
						}
						current, e := phase7DesktopGeometry()
						if e != nil {
							return e
						}
						if current.LayoutID != g.LayoutID {
							return errors.New("display changed during input")
						}
						policy, e := a.loadAgenticPhase2Settings(project)
						if e != nil {
							return e
						}
						if !policy.DesktopControl || !policy.DesktopVision || policy.DesktopVisionVerifiedModelID != settings.DesktopVisionVerifiedModelID || policy.ObserverSafetyPause != settings.ObserverSafetyPause || policy.DesktopTimeoutMinutes != settings.DesktopTimeoutMinutes {
							return errors.New("desktop settings changed during input")
						}
					} else if err := a.phase8DesktopGuard(c, project, sessionID, g, false, settings); err != nil {
						return err
					}
					now, e := phase9CollectEvidence(c, g, step, false, false)
					if e != nil {
						return e
					}
					if subsequent {
						return phase9CompareContinuation(*before, now, step)
					}
					return phase9CompareEvidence(*before, now, step)
				}
				if e := check(c, false); e != nil {
					return e
				}
				c = context.WithValue(c, phase9InputGuardKey{}, phase9InputGuard(check))
			}
			reviewed = nil
			holdsInput := step.Instruction == "hold" || step.Instruction == "drag" || step.Instruction == "kb"
			if holdsInput {
				a.phase7DesktopMu.Lock()
				a.phase7DesktopInputAllowed = true
				a.phase7DesktopMu.Unlock()
			}
			e := phase7ApplyDesktopInstruction(c, step, g)
			if holdsInput && step.Instruction != "hold" {
				a.phase7DesktopMu.Lock()
				a.phase7DesktopInputAllowed = false
				a.phase7DesktopMu.Unlock()
			}
			return e
		},
		wait: phase8Wait, publish: a.phase7SetState,
		release: func() {
			a.phase7DesktopMu.Lock()
			if a.phase7DesktopInputAllowed {
				phase7ReleaseHeldInput()
				a.phase7DesktopInputAllowed = false
			}
			a.phase7DesktopMu.Unlock()
		},
	}
	result, screen, runErr := phase8RunSequence(taskCtx, sequence, s, session.DesktopOriginalObjective, session.DesktopUserInstruction, timeout, settings.ObserverSafetyPause, ops)
	if len(screen) > 0 && (result.Status == "completed" || result.Status == "replan") {
		finalCtx, done := context.WithTimeout(taskCtx, timeout)
		defer done()
		// The last capture already holds a matching immutable metadata snapshot.
		result.DesktopEvidence = captureEvidence
		if e := ops.guard(finalCtx); e != nil {
			result.Status = "interrupted"
			result.Error = e.Error()
			a.phase7SetState(result)
			return result, nil, e
		}
		prepared, e := phase9PrepareScreenshot(finalCtx, screen, view)
		if e != nil {
			result.Status = "interrupted"
			result.Error = "Could not prepare fresh desktop evidence: " + e.Error()
			a.phase7SetState(result)
			return result, nil, e
		}
		screen = prepared
		result.Viewport = &view
		a.phase7SetState(result)
	} else {
		screen = nil
	}

	return result, screen, runErr
}

func (a *App) phase7EmergencyStop(project string) bool {
	a.phase7DesktopMu.Lock()
	cancel := a.phase7DesktopCancel
	running := a.phase7DesktopRunning && a.phase7DesktopState.Project == project
	if running && cancel != nil {
		cancel()
		if a.phase7DesktopInputAllowed {
			phase7ReleaseHeldInput()
		}
	}
	a.phase7DesktopMu.Unlock()
	return running
}
func (a *App) handlePhase7DesktopStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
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
	a.phase7DesktopMu.Lock()
	controlActive := a.phase7DesktopRunning && a.phase7DesktopControlActive && a.phase7DesktopState.Project == project
	a.phase7DesktopMu.Unlock()
	layout, err := phase7DesktopGeometry()
	if err != nil {
		writeJSON(w, 200, map[string]any{"state": a.phase7StateSnapshot(project), "available": false, "controlActive": controlActive, "reason": err.Error()})
		return
	}
	response := map[string]any{"state": a.phase7StateSnapshot(project), "available": true, "controlActive": controlActive, "layout": layout}
	if settings, e := a.loadAgenticPhase2Settings(project); e == nil && settings.DesktopVision {
		if ev, e := phase9CollectEvidence(r.Context(), layout, phase7DesktopInstruction{Instruction: "screenshot"}, false, false); e == nil {
			response["foreground"] = ev.Foreground
		}
	}
	writeJSON(w, 200, response)
}
func (a *App) handlePhase7DesktopStop(w http.ResponseWriter, r *http.Request) {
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
	stopped := a.phase7EmergencyStop(project)
	writeJSON(w, 200, map[string]any{"stopRequested": stopped})
}
func phase7OllamaShowURL(model ModelConfig) (string, error) {
	raw := strings.TrimSpace(model.BaseURL)
	if raw == "" {
		raw = "http://127.0.0.1:11434"
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" {
		return "", errors.New("invalid Ollama base URL")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", errors.New("vision validation requires a local Ollama server")
	}
	u.Path = "/api/show"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
func (a *App) phase7VerifyObserverVision(ctx context.Context, project string) (string, error) {
	settings, err := a.loadPhase4Settings(project)
	if err != nil {
		return "", err
	}
	model, ok := a.findModel(settings.ObserverModelID)
	if !ok || !phase4IsOllama(model) || !phase8LocalModelName(model.ModelName) {
		return "", errors.New("select a local Ollama Observer model")
	}
	target, err := phase8LocalEndpoint(model, "/api/show")
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]string{"model": model.ModelName})
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	client, closeIdle := phase8LocalHTTPClient()
	defer closeIdle()
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("Ollama model capability check failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("Ollama model capability check returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Capabilities []string `json:"capabilities"`
		RemoteHost   string   `json:"remote_host"`
		RemoteModel  string   `json:"remote_model"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return "", fmt.Errorf("invalid Ollama capability response: %w", err)
	}
	if result.RemoteHost != "" || result.RemoteModel != "" {
		return "", errors.New("desktop Observer must not forward screenshots to an Ollama cloud model")
	}
	for _, cap := range result.Capabilities {
		if strings.EqualFold(strings.TrimSpace(cap), "vision") {
			return modelIDString(model.ID), nil
		}
	}
	return "", errors.New("in order to use this feature you must select a vision-aware local model")
}
func (a *App) phase7RequireVisionModel(ctx context.Context, project string, s agenticPhase2Settings) error {
	selected, err := a.loadPhase4Settings(project)
	if err != nil {
		return err
	}
	if selected.ObserverModelID == "" || selected.ObserverModelID != s.DesktopVisionVerifiedModelID {
		return errors.New("Observer model changed or is not vision-verified; re-enable Desktop Control in settings")
	}
	return nil
}
func phase7EncodeScreenshot(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(raw)
}
func phase7DesktopStatusSummary(s phase7DesktopState) string {
	b := strings.Builder{}
	fmt.Fprintf(&b, "Desktop objective: %s\nSequence ID: %s\nStatus: %s\nLayout ID: %s\nCurrent/stopped step: %d/%d\nLast successfully completed step: %d\nLast attempted step: %d\n", s.Objective, s.SequenceID, s.Status, s.LayoutID, s.Step, s.Total, s.LastCompleted, s.Attempted)
	fmt.Fprintf(&b, "Virtual screen: left=%d top=%d width=%d height=%d monitors=%d\n", s.Layout.Left, s.Layout.Top, s.Layout.Width, s.Layout.Height, s.Layout.MonitorCount)
	for _, m := range s.Layout.Monitors {
		fmt.Fprintf(&b, "Monitor %d %s: left=%d top=%d width=%d height=%d scale=%d%% primary=%t\n", m.ID, m.Device, m.Left, m.Top, m.Width, m.Height, m.ScalePercent, m.Primary)
	}
	if s.Viewport != nil {
		v := s.Viewport
		fmt.Fprintf(&b, "Screenshot viewport: origin=(%d,%d) physical size=%dx%d zoom=%dx output=%dx%d grid=%t. Screenshot pixel (u,v) maps to virtual pixel (left+floor(u/zoom),top+floor(v/zoom)). Grid divisions refer to this viewport, not the entire virtual desktop.\n", v.Left, v.Top, v.Width, v.Height, v.Zoom, v.ImageWidth, v.ImageHeight, v.Grid)
	}
	if s.DesktopEvidence != nil && s.DesktopEvidence.Foreground != nil {
		w := s.DesktopEvidence.Foreground
		fmt.Fprintf(&b, "Foreground: %q (PID %d; executable %s; class %s; unresponsive=%t)\n", w.Title, w.PID, w.Executable, w.Class, w.Hung)
	}
	for _, e := range s.Events {
		fmt.Fprintf(&b, "%d. %s: %s; expected: %s; status: %s; attempted=%t; Observer=%s checks=%d (%dms) %s\n", e.Index, e.Action, e.Reason, e.Expected, e.Status, e.Attempted, e.ObserverDecision, e.ObserverChecks, e.DurationMS, e.Message)
	}
	for _, o := range s.Observations {
		if o.Decision != "WAIT" || o.Index == s.Step {
			fmt.Fprintf(&b, "Observer %s step %d check %d: %s (%s, %dms). Observed: %s. Reason: %s\n", o.Stage, o.Index, o.Check, o.Decision, o.Security, o.ElapsedMS, o.Observed, o.Reason)
		}
	}
	if s.Error != "" {
		b.WriteString("Error: " + s.Error + "\n")
	}
	return phase2CleanText(b.String(), 10000)
}

func phase7DesktopSequenceJSONSchema() map[string]any {
	str := func(max int) map[string]any { return map[string]any{"type": "string", "maxLength": max} }
	intVal := map[string]any{"type": "integer"}
	props := map[string]any{
		"instruction": str(30), "x": intVal, "y": intVal, "to_x": intVal, "to_y": intVal,
		"coordinates": str(12), "text": str(2000), "keys": str(100), "direction": str(12), "amount": intVal,
		"duration_ms": intVal, "window_title": str(200), "window_action": str(15), "reason": str(350), "expected": str(350),
		"monitor": intVal, "to_monitor": intVal, "region_width": intVal, "region_height": intVal, "zoom": intVal, "window_width": intVal, "window_height": intVal,
		"plain_screenshot": map[string]any{"type": "boolean"}, "inspect_accessibility": map[string]any{"type": "boolean"},
	}
	// Keep every instruction structured and unambiguous; optional fields
	// simply default to zero/empty when irrelevant to the action.
	return map[string]any{"type": "object", "properties": map[string]any{
		"objective": str(1500), "layout_id": str(24),
		"instructions": map[string]any{"type": "array", "maxItems": 64, "items": map[string]any{
			"type": "object", "properties": props, "required": []string{"instruction", "reason", "expected"}, "additionalProperties": false,
		}},
	}, "required": []string{"objective", "layout_id", "instructions"}, "additionalProperties": false}
}
