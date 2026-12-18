package main

// Agentic browser navigation is deliberately mediated by AgentGO. It provides
// reproducible HTTP/HTML link and form tools without exposing an unrestricted
// JS runtime, unbounded Chromium remote-debug port, or LAN access by default.
// Interactive single-page applications can also be tested with the separately
// permissioned Windows Desktop Control tools.
import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type agenticPhase2BrowserLink struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
	URL   string `json:"url"`
}
type agenticPhase2BrowserForm struct {
	Index  int      `json:"index"`
	Method string   `json:"method"`
	Action string   `json:"action"`
	Fields []string `json:"fields"`
}
type agenticPhase2BrowserPage struct {
	URL        string                     `json:"url"`
	Title      string                     `json:"title"`
	Text       string                     `json:"text"`
	Links      []agenticPhase2BrowserLink `json:"links"`
	Forms      []agenticPhase2BrowserForm `json:"forms"`
	HTTPStatus int                        `json:"httpStatus"`
	FetchedAt  string                     `json:"fetchedAt"`
}

func phase2NodePlainText(node *htmlCaptureNode, limit int) string {
	if node == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*htmlCaptureNode)
	walk = func(n *htmlCaptureNode) {
		if b.Len() >= limit {
			return
		}
		if n.Tag == "script" || n.Tag == "style" {
			return
		}
		if text := strings.TrimSpace(n.Text.String()); text != "" {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			if len(text) > limit-b.Len() {
				text = text[:limit-b.Len()]
			}
			b.WriteString(text)
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(node)
	return strings.Join(strings.Fields(b.String()), " ")
}
func phase2ExtractBrowserPage(raw, rawURL string, status int) agenticPhase2BrowserPage {
	result := agenticPhase2BrowserPage{URL: rawURL, HTTPStatus: status, FetchedAt: time.Now().UTC().Format(time.RFC3339), Links: []agenticPhase2BrowserLink{}, Forms: []agenticPhase2BrowserForm{}}
	doc, err := parseHTMLCaptureDocument([]byte(raw), rawURL, "text/html")
	if err != nil {
		result.Text = phase2CleanText(raw, 28000)
		return result
	}
	result.Title = doc.Metadata.Title
	result.Text = phase2NodePlainText(doc.Root, 28000)
	base, _ := url.Parse(rawURL)
	var walk func(*htmlCaptureNode)
	walk = func(node *htmlCaptureNode) {
		if node == nil {
			return
		}
		if node.Tag == "a" && len(result.Links) < 100 {
			href := strings.TrimSpace(node.Attrs["href"])
			if href != "" && base != nil {
				u, err := url.Parse(href)
				if err == nil {
					resolved := base.ResolveReference(u)
					if resolved.Scheme == "http" || resolved.Scheme == "https" {
						result.Links = append(result.Links, agenticPhase2BrowserLink{Index: len(result.Links), URL: resolved.String(), Text: phase2NodePlainText(node, 160)})
					}
				}
			}
		}
		if node.Tag == "form" && len(result.Forms) < 30 {
			action := strings.TrimSpace(node.Attrs["action"])
			target := rawURL
			if base != nil {
				if u, e := url.Parse(action); e == nil {
					target = base.ResolveReference(u).String()
				}
			}
			method := strings.ToUpper(strings.TrimSpace(node.Attrs["method"]))
			if method == "" {
				method = "GET"
			}
			fields := []string{}
			var inputs func(*htmlCaptureNode)
			inputs = func(n *htmlCaptureNode) {
				if (n.Tag == "input" || n.Tag == "textarea" || n.Tag == "select") && len(fields) < 60 {
					if name := n.Attrs["name"]; name != "" {
						fields = append(fields, name)
					}
				}
				for _, child := range n.Children {
					inputs(child)
				}
			}
			inputs(node)
			result.Forms = append(result.Forms, agenticPhase2BrowserForm{Index: len(result.Forms), Action: target, Method: method, Fields: fields})
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(doc.Root)
	return result
}
func (a *App) phase2BrowserTool(ctx context.Context, project string, s agenticPhase2Settings, req agenticPhase2ToolRequest) (agenticPhase2BrowserPage, error) {
	if !s.BrowserRead {
		return agenticPhase2BrowserPage{}, errors.New("Browser & HTTP inspection disabled")
	}
	method, target, body := "GET", strings.TrimSpace(req.URL), ""
	switch req.Action {
	case "browser_open":
		// Any public HTTP(S) page can be inspected via AgentGO's controlled client.
	case "browser_follow":
		if !s.BrowserInteract {
			return agenticPhase2BrowserPage{}, errors.New("browser clicking is disabled")
		}
		a.phase2BrowserMu.Lock()
		page, ok := a.phase2BrowserPages[project]
		a.phase2BrowserMu.Unlock()
		if !ok {
			return agenticPhase2BrowserPage{}, errors.New("open a browser page first")
		}
		if req.Index < 0 || req.Index >= len(page.Links) {
			return agenticPhase2BrowserPage{}, errors.New("link index is not on the current page")
		}
		target = page.Links[req.Index].URL
		u, e := phase2ValidateHTTPURL(s, target, "POST")
		if e != nil {
			return agenticPhase2BrowserPage{}, e
		}
		_ = u
	case "browser_submit":
		if !s.BrowserInteract {
			return agenticPhase2BrowserPage{}, errors.New("browser form submissions are disabled")
		}
		a.phase2BrowserMu.Lock()
		page, ok := a.phase2BrowserPages[project]
		a.phase2BrowserMu.Unlock()
		if !ok {
			return agenticPhase2BrowserPage{}, errors.New("open a browser page first")
		}
		if req.Index < 0 || req.Index >= len(page.Forms) {
			return agenticPhase2BrowserPage{}, errors.New("form index is not on the current page")
		}
		form := page.Forms[req.Index]
		method = form.Method
		if method != "POST" && method != "GET" {
			return agenticPhase2BrowserPage{}, errors.New("only GET/POST forms supported")
		}
		target = form.Action
		body = req.Body
		if len(body) > 8192 {
			return agenticPhase2BrowserPage{}, errors.New("form data too large")
		}
		if method == "GET" {
			parsed, e := url.Parse(target)
			if e != nil {
				return agenticPhase2BrowserPage{}, e
			}
			q := parsed.Query()
			values, e := url.ParseQuery(body)
			if e != nil {
				return agenticPhase2BrowserPage{}, e
			}
			for k, vs := range values {
				for _, v := range vs {
					q.Add(k, v)
				}
			}
			parsed.RawQuery = q.Encode()
			target = parsed.String()
			body = ""
		}
		// Explicit form interaction requires approval even for GET.
		if _, e := phase2ValidateHTTPURL(s, target, "POST"); e != nil {
			return agenticPhase2BrowserPage{}, e
		}
	case "browser_inspect":
		a.phase2BrowserMu.Lock()
		page, ok := a.phase2BrowserPages[project]
		a.phase2BrowserMu.Unlock()
		if !ok {
			return agenticPhase2BrowserPage{}, errors.New("no page is open")
		}
		return page, nil
	default:
		return agenticPhase2BrowserPage{}, fmt.Errorf("unknown browser action %q", req.Action)
	}
	r, err := a.phase2HTTPRequest(ctx, project, s, agenticPhase2ToolRequest{Action: "http", URL: target, Method: method, Body: body})
	if err != nil {
		return agenticPhase2BrowserPage{}, err
	}
	page := phase2ExtractBrowserPage(r.Content, r.URL, r.HTTPStatus)
	a.phase2BrowserMu.Lock()
	if a.phase2BrowserPages == nil {
		a.phase2BrowserPages = map[string]agenticPhase2BrowserPage{}
	}
	a.phase2BrowserPages[project] = page
	a.phase2BrowserMu.Unlock()
	return page, nil
}
