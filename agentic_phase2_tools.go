package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type agenticPhase2ToolRequest struct {
	Action string `json:"action"` // screenshot, click, type, http, browser_*
	Index  int    `json:"index,omitempty"`
	URL    string `json:"url,omitempty"`
	Method string `json:"method,omitempty"`
	Body   string `json:"body,omitempty"`
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	Text   string `json:"text,omitempty"`
}
type agenticPhase2ToolResult struct {
	Action          string              `json:"action"`
	Status          string              `json:"status"`
	Message         string              `json:"message,omitempty"`
	URL             string              `json:"url,omitempty"`
	HTTPStatus      int                 `json:"httpStatus,omitempty"`
	ContentType     string              `json:"contentType,omitempty"`
	Content         string              `json:"content,omitempty"`
	ImageBase64     string              `json:"imageBase64,omitempty"`
	EvidencePath    string              `json:"evidencePath,omitempty"`
	Truncated       bool                `json:"truncated,omitempty"`
	DesktopLayout   *phase7ScreenLayout `json:"desktopLayout,omitempty"`
	DesktopViewport *phase9Viewport     `json:"desktopViewport,omitempty"`
}

func phase2ApprovedHost(s agenticPhase2Settings, hostname string) bool {
	hostname = strings.ToLower(strings.TrimSpace(hostname))
	for _, h := range s.ApprovedHosts {
		if hostname == h {
			return true
		}
	}
	return false
}
func phase2BlockedIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || !ip.IsGlobalUnicast() {
		return true
	}
	// CGNAT and special-use ranges should not bypass the LAN default.
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		if v4[0] == 0 || v4[0] >= 224 {
			return true
		}
		if v4[0] == 192 && v4[1] == 0 && v4[2] == 0 {
			return true
		}
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return true
		}
	}
	return false
}
func phase2ValidateHTTPURL(s agenticPhase2Settings, raw string, method string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("only complete HTTP(S) URLs without embedded credentials are allowed")
	}
	if len(raw) > 2048 {
		return nil, errors.New("URL exceeds size limit")
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil && phase2BlockedIP(ip) && (!s.LocalNetwork || !phase2ApprovedHost(s, host)) {
		return nil, errors.New("network device access is disabled until this host is explicitly approved")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		if !s.LocalNetwork || !phase2ApprovedHost(s, host) {
			return nil, errors.New("local-network website is not approved for this project")
		}
	}
	if method != "GET" && method != "HEAD" {
		if !s.BrowserInteract || !phase2ApprovedHost(s, host) {
			return nil, errors.New("form submissions require Browser Interaction and an approved host")
		}
	}
	return u, nil
}
func (a *App) phase2HTTPJar(project string) http.CookieJar {
	a.phase2HTTPMu.Lock()
	defer a.phase2HTTPMu.Unlock()
	if a.phase2HTTPJars == nil {
		a.phase2HTTPJars = map[string]http.CookieJar{}
	}
	if jar := a.phase2HTTPJars[project]; jar != nil {
		return jar
	}
	jar, _ := cookiejar.New(nil)
	a.phase2HTTPJars[project] = jar
	return jar
}
func (a *App) phase2HTTPRequest(ctx context.Context, project string, s agenticPhase2Settings, req agenticPhase2ToolRequest) (agenticPhase2ToolResult, error) {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = "GET"
	}
	if method != "GET" && method != "HEAD" && method != "POST" {
		return agenticPhase2ToolResult{}, errors.New("only GET, HEAD and approved POST are available")
	}
	if !s.BrowserRead {
		return agenticPhase2ToolResult{}, errors.New("Browser & HTTP tools disabled for this project")
	}
	target, err := phase2ValidateHTTPURL(s, req.URL, method)
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	if len(req.Body) > 16384 {
		return agenticPhase2ToolResult{}, errors.New("HTTP request body must not exceed 16KB")
	}
	port := target.Port()
	if port == "" {
		if target.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		return agenticPhase2ToolResult{}, errors.New("invalid port")
	}
	// Disable proxies and pin every dial to a checked resolved IP. This prevents
	// DNS rebinding/private-address redirects from bypassing project permissions.
	transport := &http.Transport{
		DisableKeepAlives: true, MaxConnsPerHost: 2,
		DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
			host, pr, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(dialCtx, host)
			if err != nil {
				return nil, err
			}
			allowedPrivate := s.LocalNetwork && phase2ApprovedHost(s, host)
			dialer := &net.Dialer{Timeout: 8 * time.Second}
			for _, item := range ips {
				if phase2BlockedIP(item.IP) && !allowedPrivate {
					continue
				}
				if item.IP.IsUnspecified() || item.IP.IsMulticast() || item.IP.IsLinkLocalMulticast() {
					continue
				}
				conn, e := dialer.DialContext(dialCtx, network, net.JoinHostPort(item.IP.String(), pr))
				if e == nil {
					return conn, nil
				}
				err = e
			}
			if err == nil {
				err = fmt.Errorf("network target %q is blocked; other networked devices are disabled by default", host)
			}
			return nil, err
		},
	}
	defer transport.CloseIdleConnections()
	cli := &http.Client{Timeout: 20 * time.Second, Transport: transport, Jar: a.phase2HTTPJar(project), CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		_, err := phase2ValidateHTTPURL(s, r.URL.String(), r.Method)
		return err
	}}
	httpReq, err := http.NewRequestWithContext(ctx, method, target.String(), strings.NewReader(req.Body))
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	httpReq.Header.Set("User-Agent", "AgentGO-Agentic/Phase2")
	if method == "POST" {
		httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return agenticPhase2ToolResult{}, err
	}
	defer resp.Body.Close()
	result := agenticPhase2ToolResult{Action: "http", Status: "completed", URL: resp.Request.URL.String(), HTTPStatus: resp.StatusCode, ContentType: resp.Header.Get("Content-Type")}
	if method == "HEAD" {
		return result, nil
	}
	contentType := strings.ToLower(result.ContentType)
	if !(strings.HasPrefix(contentType, "text/") || strings.Contains(contentType, "json") || strings.Contains(contentType, "xml") || strings.Contains(contentType, "javascript")) {
		result.Message = "Binary response omitted"
		return result, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 196609))
	if err != nil {
		return result, err
	}
	result.Truncated = len(b) > 196608
	if result.Truncated {
		b = b[:196608]
	}
	result.Content = string(b)
	return result, nil
}
func (a *App) phase2EvidenceDir(project string) (string, error) {
	root, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(root, "observer", "evidence")
}
func (a *App) phase2DesktopTool(ctx context.Context, project string, s agenticPhase2Settings, req agenticPhase2ToolRequest) (agenticPhase2ToolResult, error) {
	switch req.Action {
	case "screenshot":
		if !s.DesktopVision {
			return agenticPhase2ToolResult{}, errors.New("Desktop Vision disabled for this project")
		}
		g, err := phase7DesktopGeometry()
		if err != nil {
			return agenticPhase2ToolResult{}, err
		}
		v, err := phase9FullView(g)
		if err != nil {
			return agenticPhase2ToolResult{}, err
		}
		v.Grid = false
		before, err := phase9CollectEvidence(ctx, g, phase7DesktopInstruction{Instruction: "screenshot"}, false, false)
		if err != nil {
			return agenticPhase2ToolResult{}, err
		}
		if err = phase9CheckSecurity(before); err != nil {
			return agenticPhase2ToolResult{}, err
		}
		image, err := phase9CaptureViewport(ctx, g, v)
		if err != nil {
			return agenticPhase2ToolResult{}, err
		}
		after, err := phase9CollectEvidence(ctx, g, phase7DesktopInstruction{Instruction: "screenshot"}, false, false)
		if err != nil {
			return agenticPhase2ToolResult{}, err
		}
		if err = phase9CheckSecurity(after); err != nil {
			return agenticPhase2ToolResult{}, err
		}
		if err = phase9ConfirmObservation(before, after); err != nil {
			return agenticPhase2ToolResult{}, err
		}
		dir, err := a.phase2EvidenceDir(project)
		if err != nil {
			return agenticPhase2ToolResult{}, err
		}
		if err = os.MkdirAll(dir, 0700); err != nil {
			return agenticPhase2ToolResult{}, err
		}
		fname := fmt.Sprintf("desktop-%d.png", time.Now().UTC().UnixNano())
		if err = atomicWriteFile(filepath.Join(dir, fname), image, 0600); err != nil {
			return agenticPhase2ToolResult{}, err
		}
		return agenticPhase2ToolResult{Action: "screenshot", Status: "completed", ImageBase64: base64.StdEncoding.EncodeToString(image), EvidencePath: filepath.Join("observer", "evidence", fname), Message: "Host desktop captured (not browser viewport).", DesktopLayout: &g, DesktopViewport: &v}, nil
	case "click", "type":
		return agenticPhase2ToolResult{}, errors.New("desktop input must use Builder desktop_sequence with Phase 8 local Observer supervision; direct Observer or browser input is disabled")
	default:
		return agenticPhase2ToolResult{}, errors.New("unsupported desktop tool")
	}
}
func (a *App) handleAgenticPhase2Tool(w http.ResponseWriter, r *http.Request) {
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
	if err = a.phase2RequireActiveTask(project); err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	var req agenticPhase2ToolRequest
	if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid tool request", 400)
		return
	}
	s, err := a.loadAgenticPhase2Settings(project)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	var result agenticPhase2ToolResult
	if req.Action == "http" {
		result, err = a.phase2HTTPRequest(ctx, project, s, req)
	} else if req.Action == "browser_screenshot" {
		result, err = a.phase2BrowserScreenshot(ctx, project, s, req.URL)
	} else if strings.HasPrefix(req.Action, "browser_") {
		page, pageErr := a.phase2BrowserTool(ctx, project, s, req)
		if pageErr != nil {
			err = pageErr
		} else {
			b, _ := json.Marshal(page)
			result = agenticPhase2ToolResult{Action: req.Action, Status: "completed", Content: string(b), URL: page.URL}
		}
	} else {
		result, err = a.phase2DesktopTool(ctx, project, s, req)
	}
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	_ = a.appendProjectActivity(project, projectActivityEntry{Kind: "agentic_tool", Status: "completed", Detail: req.Action + " completed"})
	writeJSON(w, 200, result)
}
