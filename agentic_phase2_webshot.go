package main

// Chromium screenshots use an isolated temporary profile and a per-capture
// filtering proxy. Chromium may execute page scripts, so this tool requires
// explicit approval for the target host; every attempted connection is then
// checked again by AgentGO, including HTTPS CONNECT and redirects.
import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type phase2WebshotProxy struct {
	Policy   agenticPhase2Settings
	mu       sync.Mutex
	Requests []string
}

func (p *phase2WebshotProxy) record(method, host, path string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.Requests) >= 60 {
		return
	}
	if len(path) > 180 {
		path = path[:180]
	}
	p.Requests = append(p.Requests, fmt.Sprintf("%s %s%s", method, host, path))
}
func phase2DialChecked(ctx context.Context, network, address string, s agenticPhase2Settings) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	allowPrivate := s.LocalNetwork && phase2ApprovedHost(s, host)
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	var last error
	for _, entry := range ips {
		if (phase2BlockedIP(entry.IP) && !allowPrivate) || entry.IP.IsUnspecified() || entry.IP.IsMulticast() {
			continue
		}
		conn, e := dialer.DialContext(ctx, network, net.JoinHostPort(entry.IP.String(), port))
		if e == nil {
			return conn, nil
		}
		last = e
	}
	if last != nil {
		return nil, last
	}
	return nil, fmt.Errorf("network target %q is blocked by AgentGO", host)
}
func (p *phase2WebshotProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.Method
	if method == http.MethodConnect {
		target := r.Host
		host, _, err := net.SplitHostPort(target)
		if err != nil {
			http.Error(w, "invalid CONNECT host", 400)
			return
		}
		if _, err = phase2ValidateHTTPURL(p.Policy, "https://"+target, "GET"); err != nil {
			http.Error(w, "target blocked", 403)
			return
		}
		conn, err := phase2DialChecked(r.Context(), "tcp", target, p.Policy)
		if err != nil {
			http.Error(w, "target blocked", 403)
			return
		}
		p.record("CONNECT", host, "")
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			conn.Close()
			http.Error(w, "tunnel unavailable", 500)
			return
		}
		client, reader, err := hijacker.Hijack()
		if err != nil {
			conn.Close()
			return
		}
		defer client.Close()
		defer conn.Close()
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		done := make(chan struct{})
		go func() { _, _ = io.Copy(conn, reader); close(done) }()
		_, _ = io.Copy(client, conn)
		_ = conn.Close()
		_ = client.Close()
		select {
		case <-done:
		case <-time.After(300 * time.Millisecond):
		}
		return
	}
	if method != "GET" && method != "HEAD" && method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	target := r.URL
	if target.Host == "" {
		target = &url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawQuery: r.URL.RawQuery}
	}
	if _, err := phase2ValidateHTTPURL(p.Policy, target.String(), method); err != nil {
		http.Error(w, "target blocked", 403)
		return
	}
	// Only allow POST to explicitly approved interactive hosts.
	p.record(method, target.Hostname(), target.Path)
	outbound := r.Clone(r.Context())
	outbound.URL = target
	outbound.RequestURI = ""
	outbound.Header.Del("Proxy-Authorization")
	outbound.Header.Del("Proxy-Connection")
	outbound.Header.Del("Connection")
	outbound.Header.Del("Transfer-Encoding")
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: func(ctx context.Context, n, addr string) (net.Conn, error) {
		return phase2DialChecked(ctx, n, addr, p.Policy)
	}}
	defer transport.CloseIdleConnections()
	res, err := transport.RoundTrip(outbound)
	if err != nil {
		http.Error(w, "upstream unavailable", 502)
		return
	}
	defer res.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Encoding", "Cache-Control", "Location", "Set-Cookie", "Content-Security-Policy"} {
		for _, v := range res.Header.Values(h) {
			w.Header().Add(h, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(res.Body, 4<<20))
}
func (a *App) phase2BrowserScreenshot(ctx context.Context, project string, s agenticPhase2Settings, rawURL string) (agenticPhase2ToolResult, error) {
	if !s.BrowserRead || !s.BrowserInteract {
		return agenticPhase2ToolResult{}, errors.New("browser screenshot requires Browser Inspection and Browser Interaction permissions")
	}
	u, err := phase2ValidateHTTPURL(s, rawURL, "POST")
	if err != nil {
		return agenticPhase2ToolResult{}, fmt.Errorf("approve the screenshot host before running its scripts: %w", err)
	}
	executable, err := findAgentGOBrowserExecutable()
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	proxy := &phase2WebshotProxy{Policy: s}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 6 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	tmp, err := os.MkdirTemp("", "agentgo-phase2-webshot-")
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	defer os.RemoveAll(tmp)
	dest := filepath.Join(tmp, "screen.png")
	browserCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	args := []string{"--headless=new", "--disable-gpu", "--hide-scrollbars", "--disable-extensions", "--disable-background-networking", "--disable-quic", "--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--no-first-run", "--no-default-browser-check", "--window-size=1280,800", "--screenshot=" + dest, "--user-data-dir=" + filepath.Join(tmp, "profile"), "--proxy-server=http://" + listener.Addr().String(), "--proxy-bypass-list=<-loopback>", u.String()}
	command := exec.CommandContext(browserCtx, executable, args...)
	if err = runBrowserCommand(browserCtx, command); err != nil {
		return agenticPhase2ToolResult{}, fmt.Errorf("browser screenshot failed: %w", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		return agenticPhase2ToolResult{}, errors.New("browser did not produce screenshot")
	}
	if len(data) > 8<<20 {
		return agenticPhase2ToolResult{}, errors.New("webpage screenshot larger than 8MB")
	}
	evidenceDir, err := a.phase2EvidenceDir(project)
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	if err = os.MkdirAll(evidenceDir, 0700); err != nil {
		return agenticPhase2ToolResult{}, err
	}
	file := fmt.Sprintf("browser-%d.png", time.Now().UTC().UnixNano())
	if err = atomicWriteFile(filepath.Join(evidenceDir, file), data, 0600); err != nil {
		return agenticPhase2ToolResult{}, err
	}
	// Return only destination hosts/paths; query strings and cookies may contain secrets.
	proxy.mu.Lock()
	requests := append([]string(nil), proxy.Requests...)
	proxy.mu.Unlock()
	sort.Strings(requests)
	return agenticPhase2ToolResult{Action: "browser_screenshot", Status: "completed", URL: u.String(), Content: phase2CleanText(strings.Join(requests, "\n"), 8000), Message: "Browser capture performed with AgentGO-filtered network requests.", ImageBase64: phase2EncodeImage(data), EvidencePath: filepath.ToSlash(filepath.Join("observer", "evidence", file))}, nil
}
func phase2EncodeImage(data []byte) string { return base64.StdEncoding.EncodeToString(data) }
