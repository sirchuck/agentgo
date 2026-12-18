package main

// A1-020: optional, user-initiated TLS certificate setup. Private keys are
// created on the AgentGO host and are never returned to the browser.
import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var phase5HostLabelRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func phase5ValidateHost(host string) (dns string, ip net.IP, err error) {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if len(host) == 0 || len(host) > 253 || strings.ContainsAny(host, "/\\?#@%: \t\r\n") && net.ParseIP(host) == nil {
		return "", nil, errors.New("enter a hostname or IP address without a port or scheme")
	}
	if v := net.ParseIP(host); v != nil {
		return "", v, nil
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return "", nil, errors.New("hostname required")
	}
	for _, part := range strings.Split(host, ".") {
		if !phase5HostLabelRE.MatchString(part) {
			return "", nil, errors.New("invalid hostname label")
		}
	}
	return host, nil, nil
}
func phase5Fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return strings.ToUpper(hex.EncodeToString(h[:]))
}
func phase5NewSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}
func phase5EncodeKey(k *ecdsa.PrivateKey) ([]byte, error) {
	b, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: b}), nil
}
func phase5CertDir(a *App) string { return filepath.Join(a.cfg.WorkRoot, "security", "certificates") }
func phase5CreateOrLoadCA(dir string) (*x509.Certificate, *ecdsa.PrivateKey, []byte, error) {
	certFile, keyFile := filepath.Join(dir, "agentgo-ca.pem"), filepath.Join(dir, "agentgo-ca.key")
	cb, ce := os.ReadFile(certFile)
	kb, ke := os.ReadFile(keyFile)
	if ce == nil && ke == nil {
		certBlock, _ := pem.Decode(cb)
		keyBlock, _ := pem.Decode(kb)
		if certBlock == nil || keyBlock == nil {
			return nil, nil, nil, errors.New("stored CA certificate is invalid")
		}
		cert, err := x509.ParseCertificate(certBlock.Bytes)
		if err != nil {
			return nil, nil, nil, err
		}
		key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
		if err != nil {
			return nil, nil, nil, err
		}
		if !cert.IsCA || !key.PublicKey.Equal(cert.PublicKey) {
			return nil, nil, nil, errors.New("CA public/private key mismatch")
		}
		return cert, key, cb, nil
	}
	// Never silently replace a partially present CA: it may already be trusted.
	if !errors.Is(ce, os.ErrNotExist) || !errors.Is(ke, os.ErrNotExist) {
		return nil, nil, nil, errors.New("incomplete CA key pair; repair certificate files before generating another")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	serial, err := phase5NewSerial()
	if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "AgentGO Private Device Trust CA", Organization: []string{"AgentGO Local"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	cb = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	kb, err = phase5EncodeKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	if err = atomicWriteFile(keyFile, kb, 0600); err != nil {
		return nil, nil, nil, err
	}
	if err = atomicWriteFile(certFile, cb, 0644); err != nil {
		return nil, nil, nil, err
	}
	return cert, key, cb, nil
}
func phase5GenerateTLSCert(a *App, host string) (string, error) {
	dns, ip, err := phase5ValidateHost(host)
	if err != nil {
		return "", err
	}
	dir := phase5CertDir(a)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	ca, caKey, _, err := phase5CreateOrLoadCA(dir)
	if err != nil {
		return "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	serial, err := phase5NewSerial()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: host, Organization: []string{"AgentGO Local"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{dns}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return "", err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	kb, err := phase5EncodeKey(key)
	if err != nil {
		return "", err
	}
	suffix := fmt.Sprintf("%d-%s", now.UnixNano(), fmt.Sprintf("%032x", serial)[:8])
	serverCert := filepath.Join(dir, "server-"+suffix+".pem")
	serverKey := filepath.Join(dir, "server-"+suffix+".key")
	// Certificate chain: leaf followed by local CA. The device installs ONLY
	// the public CA file; the CA private key never leaves this directory.
	caPEM, err := os.ReadFile(filepath.Join(dir, "agentgo-ca.pem"))
	if err != nil {
		return "", err
	}
	if err = atomicWriteFile(serverKey, kb, 0600); err != nil {
		return "", err
	}
	if err = atomicWriteFile(serverCert, append(certPEM, caPEM...), 0644); err != nil {
		return "", err
	}
	if _, err = x509.ParseCertificate(der); err != nil {
		return "", err
	}
	return "server-" + suffix, nil
}

var phase5GeneratedID = regexp.MustCompile(`^server-[0-9]+-[a-f0-9]{8}$`)

// A generated certificate is not activated until explicitly requested. Only
// files created in the host's certificate directory may be configured.
func phase5ConfigureTLS(a *App, id string, port int) error {
	if !phase5GeneratedID.MatchString(id) {
		return errors.New("invalid generated certificate ID")
	}
	if port < 1 || port > 65535 {
		return errors.New("HTTPS port must be between 1 and 65535")
	}
	dir, err := filepath.Abs(phase5CertDir(a))
	if err != nil {
		return err
	}
	certFile, keyFile := filepath.Join(dir, id+".pem"), filepath.Join(dir, id+".key")
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("invalid TLS certificate/key pair: %w", err)
	}
	if len(pair.Certificate) == 0 {
		return errors.New("empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	ca, err := os.ReadFile(filepath.Join(dir, "agentgo-ca.pem"))
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return errors.New("invalid local certificate authority")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return fmt.Errorf("certificate verification failed: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	original, err := os.ReadFile(a.configPath)
	if err != nil {
		return err
	}
	var cfg AppConfig
	if err = json.Unmarshal(original, &cfg); err != nil {
		return err
	}
	if port == cfg.HTTPPort || port == a.cfg.HTTPPort {
		return errors.New("HTTPS port must differ from the HTTP port")
	}
	fields := map[string]json.RawMessage{}
	if err = json.Unmarshal(original, &fields); err != nil {
		return err
	}
	for k, v := range map[string]any{"tls_cert_file": certFile, "tls_key_file": keyFile, "https_port": port} {
		fields[k], err = json.Marshal(v)
		if err != nil {
			return err
		}
	}
	updated, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	if err = atomicWriteFile(a.configPath, append(updated, '\n'), 0600); err != nil {
		return err
	}
	// Runtime listeners retain their actual ports until restart.
	a.phase5TLSRestartRequired = true
	return nil
}

func phase5ParseCertificate(path string) (*x509.Certificate, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("no public certificate found")
	}
	return x509.ParseCertificate(block.Bytes)
}
func (a *App) phase5CertificateInfo() map[string]any {
	a.mu.RLock()
	path := a.cfg.TLSCertFile
	port := a.cfg.HTTPSPort
	httpPort := a.cfg.HTTPPort
	restart := a.phase5TLSRestartRequired
	if restart {
		if raw, err := os.ReadFile(a.configPath); err == nil {
			var cfg AppConfig
			if json.Unmarshal(raw, &cfg) == nil {
				path, port = cfg.TLSCertFile, cfg.HTTPSPort
			}
		}
	}
	a.mu.RUnlock()
	result := map[string]any{"configured": false, "restartRequired": restart, "httpsPort": port, "httpPort": httpPort, "note": "Certificate setup is optional. Without trusted HTTPS, browser push notifications may not work on your device."}
	if path == "" {
		return result
	}
	cert, err := phase5ParseCertificate(path)
	if err != nil {
		result["message"] = "No usable certificate found at the configured path."
		return result
	}
	result["configured"] = true
	result["expiresAt"] = cert.NotAfter.UTC().Format(time.RFC3339)
	result["fingerprint"] = phase5Fingerprint(cert.Raw)
	result["dnsNames"] = cert.DNSNames
	ips := []string{}
	for _, ip := range cert.IPAddresses {
		ips = append(ips, ip.String())
	}
	result["ipAddresses"] = ips
	caPEM, err := os.ReadFile(filepath.Join(phase5CertDir(a), "agentgo-ca.pem"))
	if err == nil {
		if b, _ := pem.Decode(caPEM); b != nil {
			// Generating a new private CA without opting in must not replace
			// the trust material displayed for an unrelated configured cert.
			if ca, parseErr := x509.ParseCertificate(b.Bytes); parseErr == nil && cert.CheckSignatureFrom(ca) == nil {
				result["publicCertPEM"] = string(caPEM)
				result["trustFingerprint"] = phase5Fingerprint(b.Bytes)
				result["isPrivateCA"] = true
			}
		}
	}
	if result["publicCertPEM"] == nil {
		if certPEM, er := os.ReadFile(path); er == nil {
			if block, _ := pem.Decode(certPEM); block != nil {
				result["publicCertPEM"] = string(pem.EncodeToMemory(block))
				result["trustFingerprint"] = phase5Fingerprint(block.Bytes)
			}
		}
	}
	return result
}
func (a *App) handlePhase5Certificate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if r.Method == http.MethodPost {
		if !a.requireActiveSessionMatch(w, r) {
			return
		}
		var req struct {
			Action string `json:"action"`
			Host   string `json:"host"`
			ID     string `json:"id"`
			Port   int    `json:"port"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		a.phase5CertMu.Lock()
		defer a.phase5CertMu.Unlock()
		switch req.Action {
		case "generate":
			id, err := phase5GenerateTLSCert(a, req.Host)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			info := a.phase5CertificateInfo()
			info["generatedID"] = id
			if ca, err := os.ReadFile(filepath.Join(phase5CertDir(a), "agentgo-ca.pem")); err == nil {
				info["generatedPublicCertPEM"] = string(ca)
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, 200, info)
			return
		case "configure":
			if err := phase5ConfigureTLS(a, req.ID, req.Port); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			a.logf("system", "info", "AgentGO HTTPS configured; restart required to activate")
		default:
			http.Error(w, "invalid action", 400)
			return
		}
	}
	info := a.phase5CertificateInfo()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, info)
}
func (a *App) handlePhase5PublicCertificate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	info := a.phase5CertificateInfo()
	value, ok := info["publicCertPEM"].(string)
	if !ok || value == "" {
		http.Error(w, "no public certificate available", 404)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="agentgo-public-trust.crt"`)
	_, _ = w.Write([]byte(value))
}
