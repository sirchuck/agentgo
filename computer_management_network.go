package main

// Network declarations are an additional command-admission permission. They do
// not install a firewall or sandbox arbitrary child code. Exact command grants
// and the host-only policy are independently required.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const cmmMaxNetworkIntents = 16
const cmmMaxNetworkGrants = 128

var cmmErrNetworkApprovalRequired = errors.New("the declared network access needs approval for this project")
var cmmNetworkURLPattern = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>\x00]+`)

type cmmNetworkIntent struct {
	Mode     string `json:"mode"`
	Protocol string `json:"protocol"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
}

// Network scopes are authority-bearing input. Reject null/missing fields and
// duplicate keys rather than relying on encoding/json's last-value behavior.
func (intent *cmmNetworkIntent) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || len(fields) != 4 {
		return errors.New("a network endpoint requires mode, protocol, host and port")
	}
	for _, name := range []string{"mode", "protocol", "host", "port"} {
		value, ok := fields[name]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("network endpoint fields cannot be missing or null")
		}
	}
	type plainIntent cmmNetworkIntent
	var value plainIntent
	if err := cmmDecodeNetworkJSON(data, &value); err != nil {
		return err
	}
	*intent = cmmNetworkIntent(value)
	return nil
}

func cmmDecodeNetworkJSON(data []byte, target any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("network permissions require one JSON object")
	}
	check := json.NewDecoder(bytes.NewReader(trimmed))
	if err := cmmBuilderUniqueFields(check, 0); err != nil {
		return errors.New("network permissions contain duplicate or invalid fields")
	}
	var extra any
	if check.Decode(&extra) != io.EOF {
		return errors.New("send one network permission object at a time")
	}
	d := json.NewDecoder(bytes.NewReader(trimmed))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return errors.New("network permissions contain invalid or unknown fields")
	}
	return nil
}

func cmmDecodeNetworkRequest(w http.ResponseWriter, r *http.Request, req *cmmNetworkRequest) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		http.Error(w, "network permissions require a JSON request", 415)
		return false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		http.Error(w, "invalid or oversized network permission request", 400)
		return false
	}
	if err = cmmDecodeNetworkJSON(data, req); err != nil {
		http.Error(w, err.Error(), 400)
		return false
	}
	return true
}

type cmmNetworkGrant struct {
	ID        string           `json:"id"`
	Intent    cmmNetworkIntent `json:"intent"`
	Scope     string           `json:"scope"`
	CreatedAt string           `json:"createdAt"`
	ExpiresAt string           `json:"expiresAt,omitempty"`
	Sensitive bool             `json:"sensitive"`
	Reason    string           `json:"reason,omitempty"`
}
type cmmNetworkReview struct {
	ID            string           `json:"id"`
	Intent        cmmNetworkIntent `json:"intent"`
	Sensitive     bool             `json:"sensitive"`
	Reason        string           `json:"reason,omitempty"`
	AllowedScopes []string         `json:"allowedScopes"`
	CreatedAt     string           `json:"createdAt"`
	ExpiresAt     string           `json:"expiresAt"`
	Source        string           `json:"source"`
}
type cmmNetworkStore struct {
	Version int               `json:"version"`
	Project string            `json:"project"`
	Grants  []cmmNetworkGrant `json:"grants"`
}
type cmmNetworkRequest struct {
	Project    string             `json:"project"`
	Generation string             `json:"generation"`
	Action     string             `json:"action"`
	Intents    []cmmNetworkIntent `json:"intents,omitempty"`
	RequestID  string             `json:"requestId,omitempty"`
	GrantID    string             `json:"grantId,omitempty"`
	Scope      string             `json:"scope,omitempty"`
}

func cmmNormalizeNetworkIntent(intent cmmNetworkIntent) (cmmNetworkIntent, error) {
	intent.Mode = strings.ToLower(strings.TrimSpace(intent.Mode))
	intent.Protocol = strings.ToLower(strings.TrimSpace(intent.Protocol))
	intent.Host = strings.ToLower(strings.TrimSpace(intent.Host))
	if intent.Mode != "outbound" && intent.Mode != "listen" {
		return intent, errors.New("network mode must be outbound or listen")
	}
	switch intent.Protocol {
	case "http", "https", "tcp", "udp":
	default:
		return intent, errors.New("network declarations support HTTP, HTTPS, TCP and UDP only; remote administration remains unavailable")
	}
	if intent.Port < 1 || intent.Port > 65535 {
		return intent, errors.New("declare one exact network port from 1 to 65535")
	}
	if len(intent.Host) == 0 || len(intent.Host) > 253 || strings.ContainsAny(intent.Host, "/\\@?#%\x00\r\n\t ") {
		return intent, errors.New("enter one hostname or IP address without credentials or URL paths")
	}
	intent.Host = strings.TrimSuffix(intent.Host, ".")
	if strings.HasPrefix(intent.Host, "[") && strings.HasSuffix(intent.Host, "]") {
		intent.Host = strings.TrimSuffix(strings.TrimPrefix(intent.Host, "["), "]")
	}
	if intent.Mode == "listen" && (intent.Host == "*" || intent.Host == "+") {
		intent.Host = "0.0.0.0"
	}
	if intent.Host == "localhost" {
		intent.Host = "127.0.0.1"
	}
	if address, err := netip.ParseAddr(intent.Host); err == nil {
		address = address.Unmap()
		if address.Zone() != "" || address.IsMulticast() || intent.Mode == "outbound" && address.IsUnspecified() {
			return intent, errors.New("choose a specific outbound destination or a local listener address")
		}
		intent.Host = address.String()
		return intent, nil
	}
	if intent.Mode == "listen" {
		return intent, errors.New("listener bindings must use localhost or a literal local IP address")
	}
	// No DNS lookup or wildcard expansion. International names use explicit punycode.
	for _, label := range strings.Split(intent.Host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return intent, errors.New("enter one valid destination hostname")
		}
		for _, char := range label {
			if char != '-' && !(char >= 'a' && char <= 'z') && !(char >= '0' && char <= '9') {
				return intent, errors.New("enter one valid destination hostname")
			}
		}
	}
	return intent, nil
}
func cmmNetworkIntentKey(intent cmmNetworkIntent) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", intent.Mode, intent.Protocol, intent.Host, intent.Port)
}
func cmmNetworkIntentLabel(intent cmmNetworkIntent) string {
	return intent.Mode + " " + intent.Protocol + "://" + net.JoinHostPort(intent.Host, strconv.Itoa(intent.Port))
}
func cmmNetworkLocalListener(intent cmmNetworkIntent) bool {
	address, err := netip.ParseAddr(intent.Host)
	return intent.Mode == "listen" && err == nil && address.Unmap().IsLoopback()
}
func cmmNetworkSensitiveReason(intents []cmmNetworkIntent) string {
	for _, intent := range intents {
		if intent.Mode == "listen" && !cmmNetworkLocalListener(intent) {
			return "A listener outside localhost may expose an application to the LAN or Internet and needs fresh Allow Once approval. This approval does not change the firewall."
		}
	}
	return ""
}
func cmmNormalizeNetworkIntents(intents []cmmNetworkIntent) ([]cmmNetworkIntent, error) {
	if len(intents) > cmmMaxNetworkIntents {
		return nil, errors.New("declare at most 16 exact network endpoints per command")
	}
	var out []cmmNetworkIntent
	seen := map[string]bool{}
	for _, intent := range intents {
		normalized, err := cmmNormalizeNetworkIntent(intent)
		if err != nil {
			return nil, err
		}
		key := cmmNetworkIntentKey(normalized)
		if !seen[key] {
			out = append(out, normalized)
			seen[key] = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return cmmNetworkIntentKey(out[i]) < cmmNetworkIntentKey(out[j]) })
	return out, nil
}
func cmmNetworkURLIntent(raw, mode string) (cmmNetworkIntent, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Opaque != "" {
		return cmmNetworkIntent{}, errors.New("an explicit network URL could not be checked; use an ordinary HTTP or HTTPS URL")
	}
	protocol := strings.ToLower(parsed.Scheme)
	if protocol != "http" && protocol != "https" {
		return cmmNetworkIntent{}, errors.New("only HTTP and HTTPS network URLs are supported; remote administration is not allowed")
	}
	port := 80
	if protocol == "https" {
		port = 443
	}
	if parsed.Port() != "" {
		port, err = strconv.Atoi(parsed.Port())
		if err != nil {
			return cmmNetworkIntent{}, errors.New("the network URL contains an invalid port")
		}
	}
	// Retain only the origin, never URL credentials/path/query/fragment.
	return cmmNormalizeNetworkIntent(cmmNetworkIntent{Mode: mode, Protocol: protocol, Host: parsed.Hostname(), Port: port})
}
func cmmNetworkArgumentOption(arg string) (name, value string, inline bool) {
	name, value, inline = strings.Cut(strings.TrimSpace(arg), "=")
	return strings.ToLower(name), strings.Trim(value, "\"'"), inline
}
func cmmNetworkBindOption(name string) bool {
	switch name {
	case "--bind", "--bind-address", "--listen", "--listen-address", "--host", "--address", "--server-bind", "--http-address", "--urls", "-bind", "-ip":
		return true
	}
	return false
}
func cmmNetworkPortOption(name string) bool {
	switch name {
	case "--port", "--listen-port", "--http-port", "-port":
		return true
	}
	return false
}

// Inspect explicit URL and common bind arguments. Other program behavior must
// be declared and reviewed; this is not traffic interception.
func cmmNormalizeNetworkCommand(command computerManagementCommand) (computerManagementCommand, error) {
	declared, err := cmmNormalizeNetworkIntents(command.Network)
	if err != nil {
		return command, err
	}
	intents := append([]cmmNetworkIntent{}, declared...)
	port := 0
	portOption := false
	bindOption := false
	for i, arg := range command.Args {
		name, value, inline := cmmNetworkArgumentOption(arg)
		if !cmmNetworkPortOption(name) {
			continue
		}
		portOption = true
		if !inline && i+1 < len(command.Args) {
			value = command.Args[i+1]
		}
		parsed, e := strconv.Atoi(value)
		if e != nil || parsed < 1 || parsed > 65535 {
			return command, errors.New("a recognized port option must contain one exact port from 1 to 65535")
		}
		if port != 0 && port != parsed {
			return command, errors.New("multiple listener ports must be declared explicitly without ambiguous bind options")
		}
		port = parsed
	}
	for i := 0; i < len(command.Args); i++ {
		arg := command.Args[i]
		name, value, inline := cmmNetworkArgumentOption(arg)
		if cmmNetworkBindOption(name) {
			bindOption = true
			if !inline && i+1 < len(command.Args) && !strings.HasPrefix(command.Args[i+1], "-") {
				i++
				value = strings.Trim(command.Args[i], "\"'")
			}
			if value == "" {
				return command, errors.New("declare the listener address and exact port before using a bind or listen option")
			}
			for _, binding := range strings.Split(value, ";") {
				if strings.Contains(binding, "://") {
					intent, e := cmmNetworkURLIntent(binding, "listen")
					if e != nil {
						return command, e
					}
					intents = append(intents, intent)
					continue
				}
				host, bindingPort := binding, port
				if h, p, e := net.SplitHostPort(binding); e == nil {
					host = h
					bindingPort, e = strconv.Atoi(p)
					if e != nil {
						return command, errors.New("the listener port is invalid")
					}
				}
				if bindingPort == 0 {
					found := false
					for _, explicit := range declared {
						candidate, e := cmmNormalizeNetworkIntent(cmmNetworkIntent{Mode: "listen", Protocol: explicit.Protocol, Host: host, Port: explicit.Port})
						if e == nil && explicit.Mode == "listen" && candidate.Host == explicit.Host {
							intents = append(intents, explicit)
							found = true
						}
					}
					if !found {
						return command, errors.New("declare the exact listener port; a bind address alone is not a complete network scope")
					}
					continue
				}
				intent, e := cmmNormalizeNetworkIntent(cmmNetworkIntent{Mode: "listen", Protocol: "tcp", Host: host, Port: bindingPort})
				if e != nil {
					return command, e
				}
				// Bind flags do not identify the transport. Preserve explicitly
				// declared UDP or HTTP listeners instead of inventing another TCP
				// permission for the same address and port.
				matched := false
				for _, explicit := range declared {
					if explicit.Mode == "listen" && explicit.Host == intent.Host && explicit.Port == intent.Port {
						intents = append(intents, explicit)
						matched = true
					}
				}
				if !matched {
					intents = append(intents, intent)
				}
			}
			continue
		}
		if name == "--public" || name == "--public-ip" {
			if cmmNetworkSensitiveReason(declared) == "" {
				return command, errors.New("declare the application listener address and port before requesting public exposure")
			}
		}
		for _, raw := range cmmNetworkURLPattern.FindAllString(arg, -1) {
			intent, e := cmmNetworkURLIntent(raw, "outbound")
			if e != nil {
				return command, e
			}
			intents = append(intents, intent)
		}
	}
	if portOption && !bindOption {
		found := false
		for _, explicit := range declared {
			if explicit.Mode == "listen" && explicit.Port == port {
				found = true
			}
		}
		if !found {
			return command, errors.New("a port option without a bind address is ambiguous; declare its exact listener address and protocol")
		}
	}
	// An inferred scope already explicitly declared counts once.
	seen := map[string]bool{}
	unique := []cmmNetworkIntent{}
	for _, intent := range intents {
		key := cmmNetworkIntentKey(intent)
		if !seen[key] {
			unique = append(unique, intent)
			seen[key] = true
		}
	}
	command.Network, err = cmmNormalizeNetworkIntents(unique)
	if err == nil && len(command.Network) > 0 && (command.Action == "stop" || command.Action == "force-stop") {
		return command, errors.New("stopping a local process does not accept network access declarations")
	}
	return command, err
}

func (a *App) cmmNetworkStorePath(project string) (string, error) {
	root, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(root, "computer-management-network.json")
}
func (a *App) cmmLoadNetworkGrants(project string) ([]cmmNetworkGrant, error) {
	path, err := a.cmmNetworkStorePath(project)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return []cmmNetworkGrant{}, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 || rejectSymlinkPath(a.cfg.WorkRoot, path) != nil {
		return nil, errors.New("the saved network permissions cannot be read safely")
	}
	root, err := cmmOpenHostRoot(filepath.Dir(path))
	if err != nil {
		return nil, errors.New("the saved network permissions directory cannot be opened safely")
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Base(path), cmmFileOpenFlags(os.O_RDONLY), 0)
	if err != nil {
		return nil, errors.New("the saved network permissions cannot be read")
	}
	defer f.Close()
	if err = cmmCheckFileHandle(f, info); err != nil {
		return nil, errors.New("the saved network permissions file changed or is linked")
	}
	actual, err := cmmFileHandlePath(f)
	if err != nil || !computerManagementPathEqual(actual, path) {
		return nil, errors.New("the saved network permissions path changed while opening")
	}
	var store cmmNetworkStore
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 || cmmDecodeNetworkJSON(data, &store) != nil {
		return nil, errors.New("the saved network permissions are invalid; no permissions were loaded")
	}
	if store.Version != 1 || store.Project != project || len(store.Grants) > cmmMaxNetworkGrants {
		return nil, errors.New("the saved network permissions do not match this project")
	}
	ids := map[string]bool{}
	for _, g := range store.Grants {
		intent, e := cmmNormalizeNetworkIntent(g.Intent)
		_, dateErr := time.Parse(time.RFC3339Nano, g.CreatedAt)
		if e != nil || intent != g.Intent || g.ID == "" || len(g.ID) > 100 || ids[g.ID] || g.Scope != "always" || g.ExpiresAt != "" || g.Sensitive || g.Reason != "" || dateErr != nil || cmmNetworkSensitiveReason([]cmmNetworkIntent{intent}) != "" || cmmNetworkLocalListener(intent) {
			return nil, errors.New("the saved network permissions contain an invalid scope")
		}
		ids[g.ID] = true
	}
	if store.Grants == nil {
		store.Grants = []cmmNetworkGrant{}
	}
	after, err := f.Stat()
	current, pathErr := root.Lstat(filepath.Base(path))
	if err != nil || pathErr != nil || !os.SameFile(info, after) || !os.SameFile(after, current) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("the saved network permissions changed while reading")
	}
	return store.Grants, nil
}
func (a *App) cmmSaveNetworkGrants(project string, grants []cmmNetworkGrant) error {
	if len(grants) > cmmMaxNetworkGrants {
		return errors.New("the network library is full; revoke an unused permission first")
	}
	path, err := a.cmmNetworkStorePath(project)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(cmmNetworkStore{Version: 1, Project: project, Grants: grants}, "", "  ")
	if err != nil || len(b) > 1<<20 {
		return errors.New("the network permission library exceeds its size limit")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err = rejectSymlinkPath(a.cfg.WorkRoot, filepath.Dir(path)); err != nil {
		return err
	}
	return atomicWriteFileUnderRoot(a.cfg.WorkRoot, path, append(b, '\n'), 0600)
}

// State helpers require computerManagementMu. Lifecycle changes additionally
// hold sessionResetMu, following the folder/command permission lock order.
func (a *App) cmmPruneNetworkLocked(now time.Time) {
	s := &a.computerManagementState
	grants := []cmmNetworkGrant{}
	for _, g := range s.NetworkGrants {
		if !computerManagementExpired(g.ExpiresAt, now) {
			grants = append(grants, g)
		}
	}
	s.NetworkGrants = grants
	pending := []cmmNetworkReview{}
	for _, r := range s.PendingNetwork {
		if !computerManagementExpired(r.ExpiresAt, now) {
			pending = append(pending, r)
		}
	}
	s.PendingNetwork = pending
}
func (a *App) cmmDisableNetworkLocked(clearSession bool) {
	s := &a.computerManagementState
	s.PendingNetwork = []cmmNetworkReview{}
	kept := []cmmNetworkGrant{}
	if !clearSession {
		for _, g := range s.NetworkGrants {
			if g.Scope == "session" {
				kept = append(kept, g)
			}
		}
	}
	s.NetworkGrants = kept
}
func (a *App) cmmNetworkGrantsLocked() ([]cmmNetworkGrant, error) {
	grants, err := a.cmmLoadNetworkGrants(a.computerManagementState.Project)
	if err != nil {
		return nil, err
	}
	grants = append(grants, a.computerManagementState.NetworkGrants...)
	sort.Slice(grants, func(i, j int) bool { return grants[i].CreatedAt > grants[j].CreatedAt })
	return grants, nil
}
func cmmNetworkMatchingGrant(grants []cmmNetworkGrant, intent cmmNetworkIntent) (cmmNetworkGrant, bool) {
	key := cmmNetworkIntentKey(intent)
	sensitive := cmmNetworkSensitiveReason([]cmmNetworkIntent{intent}) != ""
	for _, scope := range []string{"once", "session", "always"} {
		for _, g := range grants {
			if g.Scope == scope && (!sensitive || scope == "once") && cmmNetworkIntentKey(g.Intent) == key && !computerManagementExpired(g.ExpiresAt, time.Now()) {
				return g, true
			}
		}
	}
	return cmmNetworkGrant{}, false
}
func (a *App) cmmNetworkReviewLocked(intent cmmNetworkIntent, source string) (*cmmNetworkReview, error) {
	s := &a.computerManagementState
	for _, r := range s.PendingNetwork {
		if r.Intent == intent {
			return &r, nil
		}
	}
	if len(s.PendingNetwork) >= cmmMaxNetworkIntents {
		return nil, errors.New("close an existing network review before adding another")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	reason := cmmNetworkSensitiveReason([]cmmNetworkIntent{intent})
	scopes := []string{"once", "session", "always"}
	if reason != "" {
		scopes = []string{"once"}
	}
	review := cmmNetworkReview{ID: id, Intent: intent, Sensitive: reason != "", Reason: reason, AllowedScopes: scopes, CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano), Source: source}
	s.PendingNetwork = append(s.PendingNetwork, review)
	return &review, nil
}
func (a *App) cmmNetworkReviewsLocked(intents []cmmNetworkIntent, source string) ([]cmmNetworkReview, error) {
	grants, err := a.cmmNetworkGrantsLocked()
	if err != nil {
		a.computerManagementFailClosedLocked()
		return nil, err
	}
	before := append([]cmmNetworkReview{}, a.computerManagementState.PendingNetwork...)
	out := []cmmNetworkReview{}
	for _, intent := range intents {
		if cmmNetworkLocalListener(intent) {
			continue
		}
		if _, found := cmmNetworkMatchingGrant(grants, intent); found {
			continue
		}
		review, e := a.cmmNetworkReviewLocked(intent, source)
		if e != nil {
			a.computerManagementState.PendingNetwork = before
			return nil, e
		}
		out = append(out, *review)
	}
	return out, nil
}

// Caller holds sessionResetMu; these command-admission helpers acquire only
// computerManagementMu. They do no network/DNS/process/audit I/O.
func (a *App) cmmRequestNetworkForCommandLocked(project, lease, generation string, command computerManagementCommand) ([]cmmNetworkReview, error) {
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err := a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return nil, err
	}
	a.cmmPruneNetworkLocked(time.Now())
	normalized, err := cmmNormalizeNetworkCommand(command)
	if err != nil {
		return nil, err
	}
	return a.cmmNetworkReviewsLocked(normalized.Network, "builder")
}
func (a *App) cmmRequestNetworkForCommand(ctx context.Context, project, lease, generation string, command computerManagementCommand) ([]cmmNetworkReview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.sessionResetMu.Lock()
	reviews, err := a.cmmRequestNetworkForCommandLocked(project, lease, generation, command)
	a.sessionResetMu.Unlock()
	if err == nil && len(reviews) > 0 {
		err = a.cmmRecordFileAudit(project, cmmFileAuditEvent{Action: "network_permission_request", Result: "awaiting_approval", Source: "builder"})
	}
	return reviews, err
}
func (a *App) cmmAuthorizeNetworkLocked(project, lease, generation string, command computerManagementCommand, consume bool) error {
	a.computerManagementMu.Lock()
	defer a.computerManagementMu.Unlock()
	if err := a.cmmValidateContextLocked(project, lease, generation); err != nil {
		return err
	}
	a.cmmPruneNetworkLocked(time.Now())
	normalized, err := cmmNormalizeNetworkCommand(command)
	if err != nil {
		return err
	}
	grants, err := a.cmmNetworkGrantsLocked()
	if err != nil {
		a.computerManagementFailClosedLocked()
		return err
	}
	consumed := map[string]bool{}
	for _, intent := range normalized.Network {
		if cmmNetworkLocalListener(intent) {
			continue
		}
		g, found := cmmNetworkMatchingGrant(grants, intent)
		if !found {
			return cmmErrNetworkApprovalRequired
		}
		if g.Scope == "once" {
			consumed[g.ID] = true
		}
	}
	// Missing later endpoints must not consume earlier Once permissions.
	if consume {
		kept := []cmmNetworkGrant{}
		for _, g := range a.computerManagementState.NetworkGrants {
			if !consumed[g.ID] {
				kept = append(kept, g)
			}
		}
		a.computerManagementState.NetworkGrants = kept
	}
	return nil
}
func (a *App) cmmApproveNetworkLocked(requestID, scope string) error {
	s := &a.computerManagementState
	index := -1
	for i, r := range s.PendingNetwork {
		if r.ID == requestID && !computerManagementExpired(r.ExpiresAt, time.Now()) {
			index = i
			break
		}
	}
	if index < 0 {
		return errors.New("this network review expired or was already answered")
	}
	r := s.PendingNetwork[index]
	if scope != "once" && scope != "session" && scope != "always" {
		return errors.New("choose Once, Session or Always")
	}
	intent, err := cmmNormalizeNetworkIntent(r.Intent)
	if err != nil || intent != r.Intent || cmmNetworkLocalListener(intent) {
		return errors.New("the network review is invalid; request the endpoint again")
	}
	reason := cmmNetworkSensitiveReason([]cmmNetworkIntent{intent})
	if reason != "" && scope != "once" {
		return errors.New("exposing a listener requires fresh Allow Once approval every time")
	}
	id, err := newActiveSessionID()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	g := cmmNetworkGrant{ID: id, Intent: intent, Scope: scope, CreatedAt: now.Format(time.RFC3339Nano), Sensitive: reason != "", Reason: reason}
	if scope == "once" {
		g.ExpiresAt = now.Add(computerManagementReviewLifetime).Format(time.RFC3339Nano)
	}
	if scope == "always" {
		grants, err := a.cmmLoadNetworkGrants(s.Project)
		if err != nil {
			return err
		}
		kept := []cmmNetworkGrant{}
		for _, old := range grants {
			if old.Intent != g.Intent {
				kept = append(kept, old)
			}
		}
		if err = a.cmmSaveNetworkGrants(s.Project, append(kept, g)); err != nil {
			return err
		}
	} else {
		if len(s.NetworkGrants) >= cmmMaxNetworkGrants {
			return errors.New("too many temporary network permissions; revoke an unused entry")
		}
		s.NetworkGrants = append(s.NetworkGrants, g)
	}
	s.PendingNetwork = append(s.PendingNetwork[:index], s.PendingNetwork[index+1:]...)
	return nil
}
func (a *App) cmmRevokeNetworkLocked(id string) error {
	s := &a.computerManagementState
	for i, g := range s.NetworkGrants {
		if g.ID == id {
			s.NetworkGrants = append(s.NetworkGrants[:i], s.NetworkGrants[i+1:]...)
			return nil
		}
	}
	grants, err := a.cmmLoadNetworkGrants(s.Project)
	if err != nil {
		return err
	}
	for i, g := range grants {
		if g.ID == id {
			return a.cmmSaveNetworkGrants(s.Project, append(grants[:i], grants[i+1:]...))
		}
	}
	return errors.New("this network permission was already revoked or belongs to another project")
}

func (a *App) handleComputerManagementNetwork(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req cmmNetworkRequest
	if r.Method == http.MethodPost && !cmmDecodeNetworkRequest(w, r, &req) {
		return
	}
	if r.Method == http.MethodGet {
		req.Project = r.URL.Query().Get("project")
		req.Generation = r.URL.Query().Get("generation")
	}
	if r.Method == http.MethodPost && req.Action != "request" && len(req.Intents) > 0 {
		http.Error(w, "network approval uses the stored review, not replacement endpoints", 400)
		return
	}
	var intents []cmmNetworkIntent
	var err error
	if req.Action == "request" {
		intents, err = cmmNormalizeNetworkIntents(req.Intents)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if len(intents) == 0 {
			http.Error(w, "declare at least one valid exact network endpoint", 400)
			return
		}
	}
	a.sessionResetMu.Lock()
	project, lease, ok := a.computerManagementRequestContext(w, r)
	if !ok {
		a.sessionResetMu.Unlock()
		return
	}
	busy := a.cmmFileWorkBusyLocked(1)
	a.computerManagementMu.Lock()
	if r.Method == http.MethodGet {
		err = a.computerManagementContextLocked(project, lease)
	}
	if err == nil && (req.Project != project || req.Generation != "" && req.Generation != a.computerManagementState.Generation) {
		err = errors.New("the active project or Work Session changed")
	}
	if err == nil && r.Method == http.MethodPost {
		err = a.cmmMatchContextLocked(project, lease, req.Generation)
		if err == nil && req.Action != "revoke" && req.Action != "dismiss" {
			err = a.cmmValidateContextLocked(project, lease, req.Generation)
			if err == nil && busy {
				err = errors.New("wait for active work before changing network permissions")
			}
		}
	}
	if err == nil && r.Method == http.MethodGet {
		state, stateErr := a.computerManagementResponseLocked(busy)
		a.computerManagementMu.Unlock()
		a.sessionResetMu.Unlock()
		if stateErr != nil {
			http.Error(w, "network permissions could not be loaded", 409)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "state": state})
		return
	}
	// Capture the reviewed endpoint for a metadata-only audit without accepting
	// replacement data on approve/revoke. No credentials or raw URLs enter it.
	event := cmmFileAuditEvent{OperationID: req.RequestID, Action: "network_permission_" + req.Action, Result: "requested", Source: "user"}
	if len(intents) > 0 {
		event.Path = cmmNetworkIntentLabel(intents[0])
	}
	if req.Action == "approve" || req.Action == "dismiss" {
		for _, p := range a.computerManagementState.PendingNetwork {
			if p.ID == req.RequestID {
				event.Path = cmmNetworkIntentLabel(p.Intent)
				break
			}
		}
	}
	if req.Action == "revoke" {
		if grants, e := a.cmmNetworkGrantsLocked(); e == nil {
			for _, g := range grants {
				if g.ID == req.GrantID {
					event.Path = cmmNetworkIntentLabel(g.Intent)
					event.OperationID = g.ID
					break
				}
			}
		}
	}
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	switch req.Action {
	case "request", "approve", "revoke", "dismiss":
	default:
		http.Error(w, "unknown network permission action", 400)
		return
	}
	// Audit I/O is outside admission locks. Revalidate after this write before
	// mutating any permission so reset/project changes cannot race approval.
	if err = a.cmmRecordFileAudit(project, event); err != nil {
		http.Error(w, "activity could not be recorded; network permissions were not changed", 409)
		return
	}
	a.sessionResetMu.Lock()
	busy = a.cmmFileWorkBusyLocked(1)
	a.computerManagementMu.Lock()
	err = a.cmmMatchContextLocked(project, lease, req.Generation)
	if err == nil && req.Action != "revoke" && req.Action != "dismiss" {
		err = a.cmmValidateContextLocked(project, lease, req.Generation)
		if err == nil && busy {
			err = errors.New("active work started; wait before changing network permissions")
		}
	}
	a.cmmPruneNetworkLocked(time.Now())
	var reviews []cmmNetworkReview
	if err == nil {
		switch req.Action {
		case "request":
			reviews, err = a.cmmNetworkReviewsLocked(intents, "user")
		case "approve":
			err = a.cmmApproveNetworkLocked(req.RequestID, req.Scope)
		case "revoke":
			err = a.cmmRevokeNetworkLocked(req.GrantID)
		case "dismiss":
			found := false
			for i, p := range a.computerManagementState.PendingNetwork {
				if p.ID == req.RequestID {
					a.computerManagementState.PendingNetwork = append(a.computerManagementState.PendingNetwork[:i], a.computerManagementState.PendingNetwork[i+1:]...)
					found = true
					break
				}
			}
			if !found {
				err = errors.New("this network review is no longer pending")
			}
		}
	}
	state, _ := a.computerManagementResponseLocked(busy)
	a.computerManagementMu.Unlock()
	a.sessionResetMu.Unlock()
	if err != nil {
		event.Result = "denied"
		event.ErrorCode = "network_permission_failed"
		_ = a.cmmRecordFileAudit(project, event)
		http.Error(w, err.Error(), 409)
		return
	}
	event.Result = "completed"
	if req.Action == "approve" {
		event.Result = req.Scope
	}
	response := map[string]any{"ok": true, "state": state}
	if req.Action == "request" {
		response["requests"] = reviews
	}
	if a.cmmRecordFileAudit(project, event) != nil {
		response["auditWarning"] = "Network permissions changed, but their final activity entry could not be recorded."
	}
	writeJSON(w, 200, response)
}
