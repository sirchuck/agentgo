package main

// A1-004: project-scoped, opt-in browser Web Push notifications. Uses the
// standard Web Push aes128gcm record format and VAPID ES256 signing; all
// cryptography is performed locally with the Go standard library.
import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type phase5PushSubscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		Auth   string `json:"auth"`
		P256dh string `json:"p256dh"`
	} `json:"keys"`
}
type phase5PushDevice struct {
	ID           string                 `json:"id"`
	Label        string                 `json:"label"`
	AddedAt      string                 `json:"addedAt"`
	Subscription phase5PushSubscription `json:"subscription"`
}
type phase5PushPrefs struct {
	Enabled       bool               `json:"enabled"`
	Completed     bool               `json:"completed"`
	InputRequired bool               `json:"inputRequired"`
	Errors        bool               `json:"errors"`
	Budget        bool               `json:"budget"`
	Resource      bool               `json:"resource"`
	Devices       []phase5PushDevice `json:"devices"`
}
type phase5VAPID struct {
	Private string `json:"private"`
	Public  string `json:"public"`
}

func phase5DefaultPushPrefs() phase5PushPrefs {
	return phase5PushPrefs{Completed: true, InputRequired: true, Errors: true, Budget: true, Resource: true, Devices: []phase5PushDevice{}}
}
func (a *App) phase5PushPrefsPath(project string) (string, error) {
	dir, err := a.projectSettingsDir(project)
	if err != nil {
		return "", err
	}
	return safeJoin(dir, "agentic-notifications.json")
}
func (a *App) phase5LoadPushPrefs(project string) (phase5PushPrefs, error) {
	p, err := a.phase5PushPrefsPath(project)
	if err != nil {
		return phase5PushPrefs{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return phase5DefaultPushPrefs(), nil
	}
	if err != nil {
		return phase5PushPrefs{}, err
	}
	var pref phase5PushPrefs
	if err = json.Unmarshal(b, &pref); err != nil {
		return phase5PushPrefs{}, err
	}
	if pref.Devices == nil {
		pref.Devices = []phase5PushDevice{}
	}
	return pref, nil
}
func (a *App) phase5SavePushPrefs(project string, pref phase5PushPrefs) error {
	p, err := a.phase5PushPrefsPath(project)
	if err != nil {
		return err
	}
	if len(pref.Devices) > 20 {
		return errors.New("maximum 20 registered devices per project")
	}
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(pref, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(p, append(b, '\n'), 0600)
}
func phase5DeviceID(endpoint string) string {
	h := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(h[:12])
}
func phase5ValidPushEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.Port() != "" {
		return errors.New("push endpoint must be a public HTTPS service without credentials or custom port")
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil || host == "localhost" || !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return errors.New("push endpoint cannot target a local network device")
	}
	if len(endpoint) > 2048 {
		return errors.New("push endpoint too long")
	}
	return nil
}
func phase5DecodeURLKey(value string, length int) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(b) != length {
		return nil, errors.New("invalid push key")
	}
	return b, nil
}
func phase5ValidateSubscription(s phase5PushSubscription) error {
	if err := phase5ValidPushEndpoint(s.Endpoint); err != nil {
		return err
	}
	if _, err := phase5DecodeURLKey(s.Keys.Auth, 16); err != nil {
		return err
	}
	pub, err := phase5DecodeURLKey(s.Keys.P256dh, 65)
	if err != nil {
		return err
	}
	if pub[0] != 4 {
		return errors.New("push public key must be uncompressed P-256")
	}
	if _, err = ecdh.P256().NewPublicKey(pub); err != nil {
		return errors.New("invalid P-256 push key")
	}
	return nil
}
func (a *App) phase5VAPIDPath() string {
	return filepath.Join(a.cfg.WorkRoot, "security", "push-vapid.json")
}
func (a *App) phase5LoadVAPID(create bool) (phase5VAPID, error) {
	p := a.phase5VAPIDPath()
	b, err := os.ReadFile(p)
	if err == nil {
		var k phase5VAPID
		if e := json.Unmarshal(b, &k); e != nil {
			return k, e
		}
		if _, e := phase5VAPIDPrivateKey(k); e != nil {
			return k, e
		}
		return k, nil
	}
	if !errors.Is(err, os.ErrNotExist) || !create {
		return phase5VAPID{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return phase5VAPID{}, err
	}
	d := key.D.FillBytes(make([]byte, 32))
	pub := elliptic.Marshal(elliptic.P256(), key.PublicKey.X, key.PublicKey.Y)
	k := phase5VAPID{Private: base64.RawURLEncoding.EncodeToString(d), Public: base64.RawURLEncoding.EncodeToString(pub)}
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return k, err
	}
	b, err = json.MarshalIndent(k, "", "  ")
	if err != nil {
		return k, err
	}
	if err = atomicWriteFile(p, append(b, '\n'), 0600); err != nil {
		return k, err
	}
	return k, nil
}
func phase5VAPIDPrivateKey(k phase5VAPID) (*ecdsa.PrivateKey, error) {
	d, err := phase5DecodeURLKey(k.Private, 32)
	if err != nil {
		return nil, err
	}
	private := new(big.Int).SetBytes(d)
	curve := elliptic.P256()
	if private.Sign() <= 0 || private.Cmp(curve.Params().N) >= 0 {
		return nil, errors.New("invalid VAPID private key")
	}
	x, y := curve.ScalarBaseMult(d)
	pub := base64.RawURLEncoding.EncodeToString(elliptic.Marshal(curve, x, y))
	if pub != k.Public {
		return nil, errors.New("VAPID key pair mismatch")
	}
	return &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y}, D: private}, nil
}
func phase5HKDFExtract(salt, ikm []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(ikm)
	return mac.Sum(nil)
}
func phase5HKDFExpand(prk, info []byte, n int) []byte {
	var output, previous []byte
	for counter := byte(1); len(output) < n; counter++ {
		mac := hmac.New(sha256.New, prk)
		mac.Write(previous)
		mac.Write(info)
		mac.Write([]byte{counter})
		previous = mac.Sum(nil)
		output = append(output, previous...)
	}
	return output[:n]
}

// RFC 8291 / RFC 8188 single-record aes128gcm payload.
func phase5EncryptPush(payload []byte, s phase5PushSubscription) ([]byte, error) {
	auth, err := phase5DecodeURLKey(s.Keys.Auth, 16)
	if err != nil {
		return nil, err
	}
	receiverBytes, err := phase5DecodeURLKey(s.Keys.P256dh, 65)
	if err != nil {
		return nil, err
	}
	receiver, err := ecdh.P256().NewPublicKey(receiverBytes)
	if err != nil {
		return nil, err
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := sender.ECDH(receiver)
	if err != nil {
		return nil, err
	}
	info := append([]byte("WebPush: info\x00"), receiverBytes...)
	info = append(info, sender.PublicKey().Bytes()...)
	ikm := phase5HKDFExpand(phase5HKDFExtract(auth, shared), info, 32)
	salt := make([]byte, 16)
	if _, err = rand.Read(salt); err != nil {
		return nil, err
	}
	prk := phase5HKDFExtract(salt, ikm)
	cek := phase5HKDFExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := phase5HKDFExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain := append(append([]byte{}, payload...), 2) // last record delimiter
	ciphertext := aead.Seal(nil, nonce, plain, nil)
	if len(ciphertext) > 4096 {
		return nil, errors.New("notification payload too large")
	}
	body := make([]byte, 0, 16+4+1+65+len(ciphertext))
	body = append(body, salt...)
	var rs [4]byte
	binary.BigEndian.PutUint32(rs[:], 4096)
	body = append(body, rs[:]...)
	body = append(body, 65)
	body = append(body, sender.PublicKey().Bytes()...)
	body = append(body, ciphertext...)
	return body, nil
}
func phase5VAPIDToken(k phase5VAPID, endpoint string) (string, error) {
	key, err := phase5VAPIDPrivateKey(k)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": time.Now().Add(6 * time.Hour).Unix(), "sub": "https://agentgo.frostcandy.com"})
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	signature := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
func phase5PublicIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if v := ip.To4(); v != nil {
		return v[0] != 0 && v[0] != 10 && v[0] != 127 && v[0] != 169 && v[0] != 172 && v[0] != 192 && !(v[0] == 100 && v[1] >= 64 && v[1] <= 127) && !(v[0] == 198 && (v[1] == 18 || v[1] == 19))
	}
	return true
}
func phase5PushHTTPClient() *http.Client {
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 8 * time.Second}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, addr := range ips {
			if phase5PublicIP(addr.IP) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(addr.IP.String(), port))
			}
		}
		return nil, errors.New("push service resolved to a local or non-public IP address")
	}
	return &http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func phase5SendPush(ctx context.Context, client *http.Client, k phase5VAPID, sub phase5PushSubscription, payload []byte) (int, error) {
	if err := phase5ValidateSubscription(sub); err != nil {
		return 0, err
	}
	if len(payload) > 3000 {
		return 0, errors.New("push content too large")
	}
	content, err := phase5EncryptPush(payload, sub)
	if err != nil {
		return 0, err
	}
	jwt, err := phase5VAPIDToken(k, sub.Endpoint)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, strings.NewReader(string(content)))
	if err != nil {
		return 0, err
	}
	req.Header.Set("TTL", "120")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+k.Public)
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("push provider returned HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}
func phase5EventForState(status string) (event, title string) {
	switch status {
	case "completed":
		return "completed", "Agentic task completed"
	case "needs_input", "awaiting_approval":
		return "inputRequired", "Agentic task needs input"
	case "failed", "interrupted":
		return "errors", "Agentic task interrupted"
	case "budget_paused":
		return "budget", "Agentic spending checkpoint reached"
	case "resource_paused":
		return "resource", "Agentic task paused for resources"
	}
	return "", ""
}
func phase5WantsEvent(p phase5PushPrefs, event string) bool {
	if !p.Enabled {
		return false
	}
	switch event {
	case "completed":
		return p.Completed
	case "inputRequired":
		return p.InputRequired
	case "errors":
		return p.Errors
	case "budget":
		return p.Budget
	case "resource":
		return p.Resource
	}
	return false
}
func (a *App) phase5DispatchAgenticState(s persistentAgenticState) {
	event, title := phase5EventForState(s.Status)
	if event == "" || s.Project == "" || s.SessionID == "" {
		return
	}
	go func() {
		a.phase5PushMu.Lock()
		pref, err := a.phase5LoadPushPrefs(s.Project)
		key, kerr := a.phase5LoadVAPID(false)
		a.phase5PushMu.Unlock()
		if err != nil || kerr != nil || !phase5WantsEvent(pref, event) {
			return
		}
		body := map[string]string{"title": title, "body": "Project " + s.Project + " · Open AgentGO for details.", "event": event, "url": "/?agentgo_reconnect=1"}
		payload, err := json.Marshal(body)
		if err != nil {
			return
		}
		client := phase5PushHTTPClient()
		for _, device := range pref.Devices {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			status, sendErr := phase5SendPush(ctx, client, key, device.Subscription, payload)
			cancel()
			if sendErr != nil {
				a.logf("system", "warn", "AgentGO push delivery failed for project %s (HTTP status %d); subscription endpoint omitted", s.Project, status)
				if status == 404 || status == 410 {
					a.phase5RemoveRevoked(s.Project, device.ID)
				}
			}
		}
	}()
}
func (a *App) phase5RemoveRevoked(project, id string) {
	a.phase5PushMu.Lock()
	defer a.phase5PushMu.Unlock()
	p, err := a.phase5LoadPushPrefs(project)
	if err != nil {
		return
	}
	next := p.Devices[:0]
	for _, device := range p.Devices {
		if device.ID != id {
			next = append(next, device)
		}
	}
	p.Devices = next
	_ = a.phase5SavePushPrefs(project, p)
}
func (a *App) handlePhase5Push(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	project, err := a.requireActiveProject()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if r.Method == http.MethodPost && !a.requireActiveSessionMatch(w, r) {
		return
	}
	a.phase5PushMu.Lock()
	pref, err := a.phase5LoadPushPrefs(project)
	if err != nil {
		a.phase5PushMu.Unlock()
		http.Error(w, "could not read notification settings", 500)
		return
	}
	var testDevice *phase5PushDevice
	if r.Method == http.MethodPost {
		var req struct {
			Action        string                 `json:"action"`
			Enabled       bool                   `json:"enabled"`
			Completed     bool                   `json:"completed"`
			InputRequired bool                   `json:"inputRequired"`
			Errors        bool                   `json:"errors"`
			Budget        bool                   `json:"budget"`
			Resource      bool                   `json:"resource"`
			Label         string                 `json:"label"`
			ID            string                 `json:"id"`
			Subscription  phase5PushSubscription `json:"subscription"`
		}
		if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 12*1024)).Decode(&req); err != nil {
			a.phase5PushMu.Unlock()
			http.Error(w, "invalid notification request", 400)
			return
		}
		switch req.Action {
		case "initialize":
			if r.TLS == nil {
				a.phase5PushMu.Unlock()
				http.Error(w, "push registration requires trusted HTTPS", 400)
				return
			}
			if _, err = a.phase5LoadVAPID(true); err != nil {
				a.phase5PushMu.Unlock()
				http.Error(w, "could not create push credentials", 500)
				return
			}
		case "settings":
			pref.Enabled = req.Enabled
			pref.Completed = req.Completed
			pref.InputRequired = req.InputRequired
			pref.Errors = req.Errors
			pref.Budget = req.Budget
			pref.Resource = req.Resource
		case "register":
			if r.TLS == nil {
				a.phase5PushMu.Unlock()
				http.Error(w, "push registration requires HTTPS", 400)
				return
			}
			if err = phase5ValidateSubscription(req.Subscription); err != nil {
				a.phase5PushMu.Unlock()
				http.Error(w, err.Error(), 400)
				return
			}
			id := phase5DeviceID(req.Subscription.Endpoint)
			name := strings.TrimSpace(req.Label)
			if name == "" {
				name = "This device"
			}
			if len(name) > 80 {
				name = name[:80]
			}
			entry := phase5PushDevice{ID: id, Label: name, AddedAt: time.Now().UTC().Format(time.RFC3339), Subscription: req.Subscription}
			found := false
			for i := range pref.Devices {
				if pref.Devices[i].ID == id {
					pref.Devices[i] = entry
					found = true
					break
				}
			}
			if !found {
				pref.Devices = append(pref.Devices, entry)
			}
		case "unregister":
			next := pref.Devices[:0]
			for _, d := range pref.Devices {
				if d.ID != req.ID {
					next = append(next, d)
				}
			}
			pref.Devices = next
		case "test":
			for i := range pref.Devices {
				if pref.Devices[i].ID == req.ID {
					copy := pref.Devices[i]
					testDevice = &copy
					break
				}
			}
			if testDevice == nil {
				a.phase5PushMu.Unlock()
				http.Error(w, "device not found", 404)
				return
			}
			if r.TLS == nil {
				a.phase5PushMu.Unlock()
				http.Error(w, "HTTPS required for push testing", 400)
				return
			}
		default:
			a.phase5PushMu.Unlock()
			http.Error(w, "invalid action", 400)
			return
		}
		if req.Action == "settings" || req.Action == "register" || req.Action == "unregister" {
			if err = a.phase5SavePushPrefs(project, pref); err != nil {
				a.phase5PushMu.Unlock()
				http.Error(w, "could not save notification settings", 500)
				return
			}
		}
	}
	key, keyErr := a.phase5LoadVAPID(false)
	a.phase5PushMu.Unlock()
	if testDevice != nil {
		if keyErr != nil {
			http.Error(w, "enable push notifications first", 409)
			return
		}
		payload, _ := json.Marshal(map[string]string{"title": "AgentGO test notification", "body": "Project " + project + " · Notifications are available.", "event": "test", "url": "/?agentgo_reconnect=1"})
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		status, e := phase5SendPush(ctx, phase5PushHTTPClient(), key, testDevice.Subscription, payload)
		if e != nil {
			if status == 404 || status == 410 {
				a.phase5RemoveRevoked(project, testDevice.ID)
			}
			http.Error(w, fmt.Sprintf("push service could not deliver test (HTTP status %d)", status), 502)
			return
		}
	}
	devices := make([]map[string]string, 0, len(pref.Devices))
	for _, d := range pref.Devices {
		devices = append(devices, map[string]string{"id": d.ID, "label": d.Label, "addedAt": d.AddedAt})
	}
	result := map[string]any{"enabled": pref.Enabled, "completed": pref.Completed, "inputRequired": pref.InputRequired, "errors": pref.Errors, "budget": pref.Budget, "resource": pref.Resource, "devices": devices, "https": r.TLS != nil, "serviceReady": r.TLS != nil, "vapidPublic": ""}
	if keyErr == nil {
		result["vapidPublic"] = key.Public
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, result)
}
