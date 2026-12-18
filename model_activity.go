package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"agentgo/adapters"
)

type modelActivityRoleKey struct{}
type modelActivitySessionKey struct{}
type modelActivitySession struct {
	ID      string
	Started time.Time
}

func withModelActivityRole(ctx context.Context, role string) context.Context {
	return context.WithValue(ctx, modelActivityRoleKey{}, role)
}

func copyModelActivitySession(ctx, from context.Context) context.Context {
	ctx = copyWorkModeUsage(ctx, from)
	if session, ok := from.Value(modelActivitySessionKey{}).(modelActivitySession); ok {
		return context.WithValue(ctx, modelActivitySessionKey{}, session)
	}
	return ctx
}

// Keep a server-side counter for the current persistent session across browser
// reconnects and explicit resumptions; never persist credentials or prompts.
func (a *App) withModelActivitySession(ctx context.Context, id, started string) context.Context {
	at, _ := time.Parse(time.RFC3339Nano, started)
	a.modelActivityMu.Lock()
	if a.modelActivitySessionID != id {
		a.modelActivitySessionID = id
		a.modelActivitySessionCalls = 0
	}
	a.modelActivityMu.Unlock()
	return context.WithValue(a.withWorkModeUsage(ctx), modelActivitySessionKey{}, modelActivitySession{ID: id, Started: at})
}

type modelActivityEntry struct {
	ID                       uint64 `json:"id"`
	Label                    string `json:"label"`
	Model                    string `json:"model"`
	Role                     string `json:"role"`
	InputTokens              int    `json:"inputTokens"`
	TextOnly                 bool   `json:"textOnly"`
	ConfiguredTimeoutSeconds int    `json:"configuredTimeoutSeconds,omitempty"`
	Kind                     string `json:"kind"`
	ElapsedMillis            int64  `json:"elapsedMillis"`
	TimeoutMillis            int64  `json:"timeoutMillis,omitempty"`
	HTTPTimeoutMillis        int64  `json:"httpTimeoutMillis,omitempty"`
	SessionElapsedMillis     *int64 `json:"sessionElapsedMillis,omitempty"`
	SessionCalls             int    `json:"sessionCalls,omitempty"`
	started                  time.Time
	session                  modelActivitySession
	ctx                      context.Context
}

// Estimate the assembled text (including instructions, text file parts and
// the requested schema). Binary/image/audio/video tokens are model-specific;
// do not pretend to count them. No content is retained in the registry.
func modelActivityEstimate(req adapters.Request) (int, bool) {
	n := estimateTextTokens(req.Instructions)
	textOnly := false
	for _, msg := range req.Messages {
		n += estimateTextTokens(msg.Text)
		for _, part := range msg.Parts {
			n += estimateTextTokens(part.Text)
			if len(part.Data) > 0 {
				textOnly = true
			}
		}
	}
	if req.ExpectJSON && len(req.JSONSchema) > 0 {
		if data, err := json.Marshal(req.JSONSchema); err == nil {
			n += estimateTextTokens(string(data))
		}
	}
	return n, textOnly
}

// Use the actual HTTP client's timeout and any shorter parent deadline. For
// a multi-request media job only an actual context deadline bounds the whole job.
func (a *App) beginModelActivity(ctx context.Context, model adapters.ModelConfig, req adapters.Request, httpTimeout time.Duration, kind string, job bool) func() {
	if ctx.Err() != nil {
		return func() {}
	}
	started := time.Now()
	effective := httpTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := deadline.Sub(started)
		if remaining <= 0 {
			return func() {}
		}
		if effective <= 0 || remaining < effective {
			effective = remaining
		}
	}
	tokens, textOnly := modelActivityEstimate(req)
	role, _ := ctx.Value(modelActivityRoleKey{}).(string)
	if role != "Observer" {
		role = "Builder"
	}
	session, _ := ctx.Value(modelActivitySessionKey{}).(modelActivitySession)
	label := strings.TrimSpace(model.Label)
	if label == "" {
		label = strings.TrimSpace(model.ModelName)
	}
	if label == "" {
		label = "AI"
	}
	entry := modelActivityEntry{Label: label, Model: model.ModelName, Role: role, InputTokens: tokens, TextOnly: textOnly, Kind: kind, started: started, session: session, ctx: ctx, ConfiguredTimeoutSeconds: model.TimeoutSeconds}
	if kind == "desktop verification" {
		entry.ConfiguredTimeoutSeconds = 0
	}
	if job { // configured timeout is per transport request, never a whole-job limit
		entry.HTTPTimeoutMillis = int64(model.TimeoutSeconds) * 1000
	} else if httpTimeout > 0 {
		entry.HTTPTimeoutMillis = httpTimeout.Milliseconds()
	}
	if effective > 0 {
		entry.TimeoutMillis = effective.Milliseconds()
		if entry.TimeoutMillis < 1 {
			entry.TimeoutMillis = 1
		}
	}
	a.modelActivityMu.Lock()
	if a.modelActivityActive == nil {
		a.modelActivityActive = make(map[uint64]modelActivityEntry)
	}
	a.modelActivityNextID++
	entry.ID = a.modelActivityNextID
	a.modelActivityActive[entry.ID] = entry
	if session.ID != "" && session.ID == a.modelActivitySessionID {
		a.modelActivitySessionCalls++
	}
	a.modelActivityMu.Unlock()
	remove := func() { a.modelActivityMu.Lock(); delete(a.modelActivityActive, entry.ID); a.modelActivityMu.Unlock() }
	stop := context.AfterFunc(ctx, remove)
	return func() { stop(); remove() }
}

func (a *App) executeActivityAdapter(ctx context.Context, model adapters.ModelConfig, req adapters.Request) (response adapters.Response, callErr error) {
	ctx = adapters.WithRequestActivity(ctx, func(callCtx context.Context, timeout time.Duration) func() {
		return a.beginModelActivity(callCtx, model, req, timeout, "model request", false)
	})
	if _, tracked := ctx.Value(workModeUsageContextKey{}).(workModeUsageScope); tracked {
		collector := &workModeUsageCollector{}
		ctx = adapters.WithRequestUsage(ctx, collector.observe)
		defer func() {
			collector.mu.Lock()
			attempts := append([]adapters.RequestUsage(nil), collector.attempts...)
			collector.mu.Unlock()
			a.recordWorkModeUsage(ctx, req, attempts, response, callErr)
		}()
	}
	return adapters.Execute(ctx, model, req)
}

// Dedicated media jobs may submit, poll, then download. Keep one continuous
// timer and do not infer a total deadline from their per-HTTP-request timeout.
func (a *App) executeActivityVideo(ctx context.Context, model adapters.ModelConfig, req adapters.VideoRequest) (adapters.VideoResult, error) {
	part := adapters.Part{Kind: "text", Text: req.Prompt}
	if req.StartFrame != nil || req.EndFrame != nil || len(req.ReferenceImages) > 0 {
		part.Data = []byte{1}
	}
	defer a.beginModelActivity(ctx, model, adapters.Request{Messages: []adapters.Message{{Parts: []adapters.Part{part}}}}, 0, "video job", true)()
	return adapters.ExecuteVideo(ctx, model, req)
}
func (a *App) executeActivityMesh(ctx context.Context, model adapters.ModelConfig, req adapters.MeshRequest) (adapters.MeshResult, error) {
	part := adapters.Part{Kind: "text", Text: req.Prompt}
	if req.InputImage != nil || req.SourceModel != nil || len(req.ReferenceImages) > 0 || len(req.NamedImages) > 0 {
		part.Data = []byte{1}
	}
	defer a.beginModelActivity(ctx, model, adapters.Request{Messages: []adapters.Message{{Parts: []adapters.Part{part}}}}, 0, "mesh job", true)()
	return adapters.ExecuteMesh(ctx, model, req)
}

func (a *App) modelActivitySnapshot() []modelActivityEntry {
	now := time.Now()
	a.modelActivityMu.Lock()
	defer a.modelActivityMu.Unlock()
	out := make([]modelActivityEntry, 0, len(a.modelActivityActive))
	for _, entry := range a.modelActivityActive {
		if entry.ctx.Err() != nil {
			continue
		}
		entry.ElapsedMillis = now.Sub(entry.started).Milliseconds()
		if entry.ElapsedMillis < 0 {
			entry.ElapsedMillis = 0
		}
		if entry.session.ID != "" && entry.session.ID == a.modelActivitySessionID {
			entry.SessionCalls = a.modelActivitySessionCalls
			if !entry.session.Started.IsZero() {
				elapsed := now.Sub(entry.session.Started).Milliseconds()
				if elapsed < 0 {
					elapsed = 0
				}
				entry.SessionElapsedMillis = &elapsed
			}
		}
		// Only exported display fields cross the API. No request data, IDs of
		// other sessions, headers, paths, credentials or prompts are exposed.
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

func (a *App) handleModelActivity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": a.modelActivitySnapshot()})
}
