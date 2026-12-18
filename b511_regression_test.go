package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestB511PasswordMissingEnvironmentFailsClosed(t *testing.T) {
	t.Setenv("AGENTGO_B511_TEST_PASSWORD", "")
	a := &App{cfg: AppConfig{Password: "AGENTGO_B511_TEST_PASSWORD"}, authSessions: map[string]struct{}{"oldsession": {}}}
	for _, path := range []string{"/api/auth/login", "/", "/api/projects"} {
		method := http.MethodGet
		if path == "/api/auth/login" {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, path, strings.NewReader(`{"password":"AGENTGO_B511_TEST_PASSWORD"}`))
		r.AddCookie(&http.Cookie{Name: agentGOSessionCookieName, Value: "oldsession"})
		w := httptest.NewRecorder()
		a.withWebPasswordProtection(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("protected handler reached") })).ServeHTTP(w, r)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status %d", path, w.Code)
		}
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("session issued for missing env")
		}
	}
	if !a.passwordProtectionEnabled() || !a.webPasswordLocked() {
		t.Fatal("unresolved auth should remain protected")
	}
	if err := os.Unsetenv("AGENTGO_B511_TEST_PASSWORD"); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveConfiguredWebPassword("AGENTGO_B511_TEST_PASSWORD"); err == nil {
		t.Fatal("missing env accepted")
	}
}
func TestB511PasswordResolution(t *testing.T) {
	t.Setenv("AGENTGO_B511_TEST_PASSWORD", "secret!")
	for _, c := range []struct {
		in, want string
		bad      bool
	}{
		{"AGENTGO_B511_TEST_PASSWORD", "secret!", false}, {"env:AGENTGO_B511_TEST_PASSWORD", "secret!", false}, {"literal:AGENTGO_B511_TEST_PASSWORD", "AGENTGO_B511_TEST_PASSWORD", false}, {"literal:p@ss!", "p@ss!", false}, {"p@ss!", "", true}, {"AGENTGO-B511-UNSET", "", true}, {"", "", false}, {"env:", "", true}, {"literal:", "", true},
	} {
		v, err := resolveConfiguredWebPassword(c.in)
		if v != c.want || (err != nil) != c.bad {
			t.Fatalf("case %q: unexpected result, error %v", c.in, err)
		}
	}
}
func TestB511PasswordRealLogin(t *testing.T) {
	t.Setenv("AGENTGO_B511_TEST_PASSWORD", "actualsecret")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"password":"AGENTGO_B511_TEST_PASSWORD","failed_password_count":0,"https_port":5227,"custom":"preserve"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: AppConfig{Password: "AGENTGO_B511_TEST_PASSWORD"}, configPath: path}
	for _, c := range []struct {
		password string
		status   int
	}{{"AGENTGO_B511_TEST_PASSWORD", 401}, {"actualsecret", 200}} {
		r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"`+c.password+`"}`))
		w := httptest.NewRecorder()
		a.handleWebLogin(w, r)
		if w.Code != c.status {
			t.Fatalf("status %d expected %d", w.Code, c.status)
		}
		if c.status == 200 && w.Header().Get("Set-Cookie") == "" {
			t.Fatal("no session")
		}
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"custom": "preserve"`) {
		t.Fatal("custom field lost")
	}
}
func TestB511CertificateOptIn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	initial := []byte(`{"http_port":5226,"https_port":0,"password":"env:TEST","custom":{"preserve":true}}`)
	if err := os.WriteFile(path, initial, 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: AppConfig{WorkRoot: dir, HTTPPort: 5226, HTTPSPort: 0}, configPath: path}
	id, err := phase5GenerateTLSCert(a, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != string(initial) {
		t.Fatal("generation changed config before opt-in")
	}
	for _, c := range []struct {
		id   string
		port int
	}{{"../unsafe", 5227}, {id, 0}, {id, 65536}, {id, 5226}} {
		if err := phase5ConfigureTLS(a, c.id, c.port); err == nil {
			t.Fatal("invalid activation accepted")
		}
	}
	data, _ = os.ReadFile(path)
	if string(data) != string(initial) {
		t.Fatal("rejected config changed")
	}
	if err := phase5ConfigureTLS(a, id, 5227); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	var cfg map[string]any
	if err = json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["https_port"] != float64(5227) || cfg["password"] != "env:TEST" || cfg["custom"].(map[string]any)["preserve"] != true {
		t.Fatalf("wrong config: %v", cfg)
	}
	if a.cfg.HTTPSPort != 0 {
		t.Fatal("running listener port changed before restart")
	}
	info := a.phase5CertificateInfo()
	if info["configured"] != true || info["httpsPort"] != 5227 || info["restartRequired"] != true {
		t.Fatalf("bad certificate info: %v", info)
	}
	if err = os.WriteFile(cfg["tls_key_file"].(string), []byte("bad key"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = phase5ConfigureTLS(a, id, 5228); err == nil {
		t.Fatal("bad certificate pair accepted")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(data) {
		t.Fatal("failed activation changed existing config")
	}
}
