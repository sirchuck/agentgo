package main

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Detailed logs are opt-in and contain bounded outcome/error data only. Callers
// must not pass full prompts, file bodies, credentials, or raw provider replies.
// Secrets carries extra command-argument values solely for redaction; it is
// never serialized or returned in the activity UI.
type cmmDiagnosticEvent struct {
	Timestamp   string   `json:"timestamp"`
	OperationID string   `json:"operationId,omitempty"`
	Source      string   `json:"source"`
	Stage       string   `json:"stage"`
	Result      string   `json:"result"`
	ErrorCode   string   `json:"errorCode,omitempty"`
	Message     string   `json:"message,omitempty"`
	Output      string   `json:"output,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
	Secrets     []string `json:"-"`
}

func cmmBoundDiagnostic(value string, limit int) string {
	if len(value) > limit {
		return strings.ToValidUTF8(value[:limit], "") + "…"
	}
	return strings.ToValidUTF8(value, "")
}
func (a *App) cmmRedactDiagnostic(project string, event cmmDiagnosticEvent) (cmmDiagnosticEvent, error) {
	configured, secrets, err := a.cmmCommandSecrets(project)
	if err != nil {
		return cmmDiagnosticEvent{}, errors.New("could not load diagnostic redaction settings")
	}
	secrets = append(secrets, event.Secrets...)
	event.Secrets = nil
	clean := func(value string, width int) string {
		// Bound caller input before a regex/replacer scan. Also remove partial
		// known secrets at a trimmed boundary, then bound the redacted result.
		trimmed := len(value) > 512<<10
		if trimmed {
			value = value[:512<<10]
			event.Truncated = true
		}
		value = cmmRedactOutputEdges(value, configured, secrets, false, trimmed)
		if len(value) > width {
			event.Truncated = true
		}
		return cmmBoundDiagnostic(value, width)
	}
	metadata := func(value string, width int) string {
		value = clean(value, width)
		return strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return ' '
			}
			return r
		}, value)
	}
	event.OperationID = metadata(event.OperationID, 100)
	event.Source = metadata(event.Source, 40)
	event.Stage = metadata(event.Stage, 80)
	event.Result = metadata(event.Result, 160)
	event.ErrorCode = metadata(event.ErrorCode, 160)
	event.Message = clean(event.Message, 4096)
	event.Output = clean(event.Output, 16384)
	event.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	return event, nil
}
func (a *App) cmmRecordDiagnostic(project string, event cmmDiagnosticEvent) error {
	settings, err := a.cmmLoadActivitySettings(project)
	if err != nil {
		return err
	}
	if !settings.DetailedDiagnostics {
		return nil
	}
	event, err = a.cmmRedactDiagnostic(project, event)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	// Escaped control characters can expand JSON up to sixfold. Fit complete
	// UTF-8 values rather than ever persisting an unreadable partial JSON line.
	for len(raw) > 60<<10 {
		event.Truncated = true
		if len(event.Output) > 1024 {
			event.Output = cmmBoundDiagnostic(event.Output, len(event.Output)/2)
		} else if len(event.Message) > 512 {
			event.Message = cmmBoundDiagnostic(event.Message, len(event.Message)/2)
		} else {
			return errors.New("Computer Management diagnostic metadata exceeds its record limit")
		}
		raw, err = json.Marshal(event)
		if err != nil {
			return err
		}
	}
	cmmStorageMu.Lock()
	defer cmmStorageMu.Unlock()
	settings, err = a.cmmLoadActivitySettings(project)
	if err != nil {
		return err
	}
	if !settings.DetailedDiagnostics {
		return nil
	} // Explicit disable wins before persistence.
	return a.cmmAppendLogLocked(project, "diagnostics", append(raw, '\n'), settings)
}
