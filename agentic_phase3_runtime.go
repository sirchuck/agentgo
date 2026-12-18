package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type phase3Process struct {
	mu            sync.Mutex
	project       string
	cmd           *exec.Cmd
	controller    *agenticProcessController
	proxyServer   *http.Server
	proxyListener net.Listener
	logFile       *os.File
	logPath       string
	pid           int
	startedAt     string
	status        string
	exitCode      *int
	lastError     string
	previewPort   int
	previewHTTPS  bool
}
type phase3ProcessCard struct {
	Project    string `json:"project"`
	Status     string `json:"status"`
	PID        int    `json:"pid,omitempty"`
	StartedAt  string `json:"startedAt,omitempty"`
	ExitCode   *int   `json:"exitCode,omitempty"`
	Error      string `json:"error,omitempty"`
	PreviewURL string `json:"previewUrl,omitempty"`
	LogFile    string `json:"logFile,omitempty"`
}

func (a *App) phase3ProjectRunning(project string) bool {
	a.phase3RuntimeMu.Lock()
	p := a.phase3Processes[project]
	a.phase3RuntimeMu.Unlock()
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status == "running" || p.status == "starting" || p.status == "stopping"
}
func (a *App) phase3ProcessCard(project string, r *http.Request) phase3ProcessCard {
	a.phase3RuntimeMu.Lock()
	p := a.phase3Processes[project]
	a.phase3RuntimeMu.Unlock()
	c := phase3ProcessCard{Project: project, Status: "stopped"}
	if p == nil {
		return c
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c.Status = p.status
	c.PID = p.pid
	c.StartedAt = p.startedAt
	c.ExitCode = p.exitCode
	c.Error = p.lastError
	c.LogFile = filepath.Base(p.logPath)
	if p.status == "running" && p.previewPort > 0 {
		scheme := "http"
		if p.previewHTTPS {
			scheme = "https"
		}
		hostname := r.Host
		if host, _, err := net.SplitHostPort(hostname); err == nil {
			hostname = host
		}
		if hostname == "" {
			hostname = "localhost"
		}
		c.PreviewURL = scheme + "://" + net.JoinHostPort(hostname, strconv.Itoa(p.previewPort)) + "/"
	}
	return c
}

type phase3LimitedWriter struct {
	mu        sync.Mutex
	file      io.Writer
	remaining int64
}

func (w *phase3LimitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if w.remaining <= 0 {
		return n, nil
	}
	if int64(n) > w.remaining {
		p = p[:int(w.remaining)]
	}
	_, err := w.file.Write(p)
	w.remaining -= int64(len(p))
	return n, err
}
func (a *App) phase3LogPath(project, kind string) (string, error) {
	d, e := a.projectSettingsDir(project)
	if e != nil {
		return "", e
	}
	d = filepath.Join(d, "runtime-logs")
	if e = os.MkdirAll(d, 0700); e != nil {
		return "", e
	}
	return filepath.Join(d, kind+"-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".log"), nil
}
func (a *App) phase3RunBuildOrTest(project, kind string) (map[string]any, error) {
	s, e := a.loadPhase3Settings(project)
	if e != nil {
		return nil, e
	}
	if !s.Reviewed {
		return nil, errors.New("review the project's Agentic settings first")
	}
	if a.phase3ProjectRunning(project) {
		return nil, errors.New("stop the running project before building or testing")
	}
	cmdline := s.BuildCommand
	if kind == "test" {
		cmdline = s.TestCommand
	}
	args, e := phase3SplitArgs(cmdline)
	if e != nil {
		return nil, e
	}
	if len(args) == 0 {
		return nil, errors.New("configure the " + kind + " command first")
	}
	root, e := a.projectWorkRoot(project)
	if e != nil {
		return nil, e
	}
	if kind == "build" {
		if _, e = a.phase3CreateBackup(project, "before build"); e != nil {
			return nil, e
		}
	}
	name, e := a.phase3LogPath(project, kind)
	if e != nil {
		return nil, e
	}
	f, e := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.Dir = root
	command.Env = os.Environ()
	limited := &phase3LimitedWriter{file: f, remaining: 4 << 20}
	command.Stdout = limited
	command.Stderr = limited
	started := time.Now()
	err := command.Run()
	status := "passed"
	if err != nil {
		status = "failed"
	}
	if ctx.Err() != nil {
		status = "timed_out"
	}
	detail := fmt.Sprintf("%s finished in %s (log: %s)", kind, time.Since(started).Truncate(time.Millisecond), filepath.Base(name))
	if err != nil {
		detail += "; " + err.Error()
	}
	_ = a.appendProjectActivity(project, projectActivityEntry{Kind: "runtime_" + kind, Status: status, Detail: detail})
	if kind == "test" {
		d, ee := a.projectSettingsDir(project)
		if ee == nil {
			b, _ := json.Marshal(map[string]any{"status": status, "logFile": filepath.Base(name), "time": time.Now().UTC().Format(time.RFC3339)})
			_ = atomicWriteFile(filepath.Join(d, "runtime-test-status.json"), append(b, '\n'), 0600)
		}
	}
	if err == nil && kind == "build" {
		if _, e = a.phase3CreateBackup(project, "successful build"); e != nil {
			return nil, fmt.Errorf("build succeeded but post-build snapshot failed: %w", e)
		}
	}
	result := map[string]any{"status": status, "elapsedMs": time.Since(started).Milliseconds(), "logFile": filepath.Base(name)}
	if err != nil {
		result["error"] = err.Error()
	}
	return result, nil
}
func (a *App) phase3StartProject(project string) (phase3ProcessCard, error) {
	s, e := a.loadPhase3Settings(project)
	if e != nil {
		return phase3ProcessCard{}, e
	}
	if !s.Reviewed {
		return phase3ProcessCard{}, errors.New("review the project's Agentic settings first")
	}
	rel, e := safeProjectRelativePath(s.RunExecutable)
	if e != nil {
		return phase3ProcessCard{}, errors.New("configure the run executable first")
	}
	root, e := a.projectWorkRoot(project)
	if e != nil {
		return phase3ProcessCard{}, e
	}
	path, e := safeJoin(root, rel)
	if e != nil {
		return phase3ProcessCard{}, e
	}
	if e = pathSymlinkError(root, path); e != nil {
		return phase3ProcessCard{}, e
	}
	st, e := os.Stat(path)
	if e != nil {
		return phase3ProcessCard{}, e
	}
	if !st.Mode().IsRegular() {
		return phase3ProcessCard{}, errors.New("run executable must be a regular file")
	}
	args, e := phase3SplitArgs(s.RunArgs)
	if e != nil {
		return phase3ProcessCard{}, e
	}
	a.phase3RuntimeMu.Lock()
	if a.phase3Processes == nil {
		a.phase3Processes = map[string]*phase3Process{}
	}
	prior := a.phase3Processes[project]
	if prior != nil {
		prior.mu.Lock()
		busy := prior.status == "running" || prior.status == "starting" || prior.status == "stopping"
		prior.mu.Unlock()
		if busy {
			a.phase3RuntimeMu.Unlock()
			return phase3ProcessCard{}, errors.New("project already running")
		}
	}
	p := &phase3Process{project: project, status: "starting"}
	a.phase3Processes[project] = p
	a.phase3RuntimeMu.Unlock()
	rollback := func(err error) (phase3ProcessCard, error) {
		p.mu.Lock()
		p.status = "failed"
		p.lastError = err.Error()
		p.mu.Unlock()
		return phase3ProcessCard{}, err
	}
	logPath, e := a.phase3LogPath(project, "process")
	if e != nil {
		return rollback(e)
	}
	f, e := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return rollback(e)
	}
	cmd := exec.Command(path, args...)
	cmd.Dir = root
	cmd.Env = os.Environ()
	out := &phase3LimitedWriter{file: f, remaining: 8 << 20}
	cmd.Stdout = out
	cmd.Stderr = out
	controller, e := newAgenticProcessController(cmd)
	if e != nil {
		f.Close()
		return rollback(e)
	}
	if e = cmd.Start(); e != nil {
		controller.Close()
		f.Close()
		return rollback(e)
	}
	if e = controller.AfterStart(cmd); e != nil {
		controller.Force(cmd)
		_ = cmd.Wait()
		controller.Close()
		f.Close()
		return rollback(e)
	}
	p.mu.Lock()
	p.cmd = cmd
	p.controller = controller
	p.logFile = f
	p.logPath = logPath
	p.pid = cmd.Process.Pid
	p.status = "running"
	p.startedAt = time.Now().UTC().Format(time.RFC3339)
	p.mu.Unlock()
	if s.ProxyEnabled {
		if e = a.phase3StartProxy(p, s); e != nil {
			a.phase3StopProject(project)
			return rollback(fmt.Errorf("preview could not start: %w", e))
		}
	}
	go func() {
		err := cmd.Wait()
		p.mu.Lock()
		defer p.mu.Unlock()
		if err != nil {
			p.lastError = err.Error()
		}
		if cmd.ProcessState != nil {
			code := cmd.ProcessState.ExitCode()
			p.exitCode = &code
		}
		if p.status != "stopped" {
			p.status = "exited"
		}
		if p.proxyServer != nil {
			_ = p.proxyServer.Close()
			p.proxyServer = nil
			p.previewPort = 0
		}
		if p.controller != nil {
			_ = p.controller.Close()
			p.controller = nil
		}
		if p.logFile != nil {
			_ = p.logFile.Close()
			p.logFile = nil
		}
		_ = a.appendProjectActivity(project, projectActivityEntry{Kind: "runtime_process", Status: p.status, Detail: fmt.Sprintf("process %d exited", p.pid)})
	}()
	_ = a.appendProjectActivity(project, projectActivityEntry{Kind: "runtime_process", Status: "started", Detail: fmt.Sprintf("process pid=%d", p.pid)})
	return a.phase3ProcessCard(project, &http.Request{Host: "localhost"}), nil
}
func (a *App) phase3StopProject(project string) error {
	a.phase3RuntimeMu.Lock()
	p := a.phase3Processes[project]
	a.phase3RuntimeMu.Unlock()
	if p == nil {
		return nil
	}
	p.mu.Lock()
	if p.status != "running" && p.status != "starting" {
		p.mu.Unlock()
		return nil
	}
	p.status = "stopping"
	cmd, controller := p.cmd, p.controller
	if p.proxyServer != nil {
		_ = p.proxyServer.Close()
		p.proxyServer = nil
		p.previewPort = 0
	}
	p.mu.Unlock()
	if controller != nil {
		controller.Graceful(cmd)
	} else if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	go func() {
		time.Sleep(3 * time.Second)
		p.mu.Lock()
		active := p.status == "stopping"
		p.mu.Unlock()
		if active && controller != nil {
			controller.Force(cmd)
		}
	}()
	return nil
}
func (a *App) phase3StartProxy(p *phase3Process, s phase3RuntimeSettings) error {
	tlsEnabled := false
	if a.cfg.HTTPSPort > 0 {
		tlsEnabled, _ = tlsListenerReady(a.cfg)
	}
	addr := listenAddress(a.cfg.BindHost, s.ProxyPort)
	listener, e := net.Listen("tcp", addr)
	if e != nil {
		return e
	}
	project := p.project
	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", s.WebPort))
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{Proxy: nil, DisableKeepAlives: false, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.WebPort)))
	}}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "Project web server is not available", http.StatusBadGateway)
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		headers := resp.Header.Values("Set-Cookie")
		resp.Header.Del("Set-Cookie")
		for _, header := range headers {
			cookieName := strings.TrimSpace(strings.SplitN(header, "=", 2)[0])
			if strings.EqualFold(cookieName, agentGOSessionCookieName) {
				continue
			}
			resp.Header.Add("Set-Cookie", header)
		}
		return nil
	}
	original := proxy.Director
	proxy.Director = func(r *http.Request) {
		original(r)
		r.Host = target.Host
		// Never pass AgentGO authentication cookies or headers to project code.
		cookies := r.Cookies()
		r.Header.Del("Cookie")
		for _, c := range cookies {
			if c.Name != agentGOSessionCookieName {
				r.AddCookie(c)
			}
		}
		r.Header.Del("Authorization")
		r.Header.Del("Proxy-Authorization")
		r.Header.Del("X-AgentGO-Session")
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !a.hasValidWebSession(r) || a.webPasswordLocked() {
			http.Error(w, "Sign in to AgentGO before opening a project", http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		active := p.status == "running"
		p.mu.Unlock()
		if !active {
			http.Error(w, "Project is not running", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 1 << 20}
	p.mu.Lock()
	p.proxyListener = listener
	p.proxyServer = server
	p.previewPort = s.ProxyPort
	p.previewHTTPS = tlsEnabled
	p.mu.Unlock()
	go func() {
		var serveErr error
		if tlsEnabled {
			serveErr = server.ServeTLS(listener, a.cfg.TLSCertFile, a.cfg.TLSKeyFile)
		} else {
			serveErr = server.Serve(listener)
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			a.logf("system", "error", "Project preview %s failed: %v", project, serveErr)
		}
	}()
	return nil
}
func (a *App) handlePhase3Runtime(w http.ResponseWriter, r *http.Request) {
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, e := a.requireActiveProject()
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	if r.Method == http.MethodGet {
		settings, e := a.loadPhase3Settings(project)
		if e != nil {
			http.Error(w, e.Error(), 500)
			return
		}
		writeJSON(w, 200, map[string]any{"settings": settings, "process": a.phase3ProcessCard(project, r)})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if e = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); e != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	switch req.Action {
	case "stop":
		e = a.phase3StopProject(project)
		if e != nil {
			http.Error(w, e.Error(), 409)
			return
		}
	case "restart":
		a.phase3OperationMu.Lock()
		defer a.phase3OperationMu.Unlock()
		if a.phase3ProjectRunning(project) {
			_ = a.phase3StopProject(project)
			deadline := time.Now().Add(10 * time.Second)
			for a.phase3ProjectRunning(project) && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
			}
			if a.phase3ProjectRunning(project) {
				http.Error(w, "existing process has not stopped", 409)
				return
			}
		}
		_, e = a.phase3StartProject(project)
		if e != nil {
			http.Error(w, e.Error(), 409)
			return
		}
	case "start":
		a.phase3OperationMu.Lock()
		_, e = a.phase3StartProject(project)
		a.phase3OperationMu.Unlock()
		if e != nil {
			http.Error(w, e.Error(), 409)
			return
		}
	case "build", "test":
		a.phase3OperationMu.Lock()
		result, ee := a.phase3RunBuildOrTest(project, req.Action)
		a.phase3OperationMu.Unlock()
		if ee != nil {
			http.Error(w, ee.Error(), 409)
			return
		}
		writeJSON(w, 200, result)
		return
	default:
		http.Error(w, "unknown runtime action", 400)
		return
	}
	writeJSON(w, 200, map[string]any{"process": a.phase3ProcessCard(project, r)})
}
func (a *App) handlePhase3RuntimeLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, e := a.requireActiveProject()
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		name = a.phase3ProcessCard(project, r).LogFile
	}
	if filepath.Base(name) != name || !strings.HasSuffix(name, ".log") || strings.ContainsAny(name, "/\\:") {
		http.Error(w, "invalid log name", 400)
		return
	}
	d, e := a.projectSettingsDir(project)
	if e != nil {
		http.Error(w, e.Error(), 500)
		return
	}
	p, e := safeJoin(d, "runtime-logs", name)
	if e != nil {
		http.Error(w, "invalid log path", 400)
		return
	}
	info, e := os.Lstat(p)
	if e != nil || !info.Mode().IsRegular() {
		http.Error(w, "log unavailable", 404)
		return
	}
	f, e := os.Open(p)
	if e != nil {
		http.Error(w, "log unavailable", 500)
		return
	}
	defer f.Close()
	if info.Size() > 1<<20 {
		_, _ = f.Seek(info.Size()-(1<<20), io.SeekStart)
	}
	b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"log": string(bytes.ToValidUTF8(b, []byte("?"))), "file": name})
}
