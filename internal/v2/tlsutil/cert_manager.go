package tlsutil

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// CertManager unifies HTTPS panel TLS and Hysteria2 QUIC TLS under a single certificate source.
// When a public domain is configured, it uses Go native acme/autocert (HTTP-01 / TLS-ALPN-01);
// otherwise it generates and persists a reusable self-signed ECDSA P-256 certificate on disk.
type CertManager struct {
	dataDir    string
	domain     string
	publicHost string
	acmeMgr    *autocert.Manager

	mu               sync.RWMutex
	selfCert         *tls.Certificate
	certPath         string
	keyPath          string
	lastExportedLeaf []byte
	onCertUpdated    func()
}

// NewCertManager creates a CertManager storing cached ACME or persistent self-signed certs under dataDir/certs.
func NewCertManager(dataDir, domain, publicHost string) (*CertManager, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("cert data directory is required")
	}
	certDir := filepath.Join(dataDir, "certs")
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		return nil, fmt.Errorf("create cert dir: %w", err)
	}

	domain = strings.TrimSpace(strings.ToLower(domain))
	publicHost = strings.TrimSpace(publicHost)

	cm := &CertManager{
		dataDir:    certDir,
		domain:     domain,
		publicHost: publicHost,
		certPath:   filepath.Join(certDir, "gateway.crt"),
		keyPath:    filepath.Join(certDir, "gateway.key"),
	}

	// Always ensure a persistent self-signed fallback cert exists so Hysteria2 and IP access work immediately.
	if err := cm.ensureSelfSigned(); err != nil {
		return nil, err
	}

	if domain != "" {
		cm.acmeMgr = &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(domain),
			Cache:      autocert.DirCache(filepath.Join(certDir, "acme")),
		}
		// Immediately hydrate already-exported ACME cert on boot so Hysteria2 starts with
		// the trusted Let's Encrypt certificate instead of reverting to self-signed gateway.crt.
		cm.loadExistingACMEFiles()
	}
	return cm, nil
}

// SetOnCertUpdated registers a callback fired whenever a new or renewed ACME certificate is exported to disk.
func (cm *CertManager) SetOnCertUpdated(fn func()) {
	cm.mu.Lock()
	cm.onCertUpdated = fn
	cm.mu.Unlock()
}

func (cm *CertManager) loadExistingACMEFiles() {
	acmeCertPath := filepath.Join(cm.dataDir, "acme-shared.crt")
	acmeKeyPath := filepath.Join(cm.dataDir, "acme-shared.key")
	pair, err := tls.LoadX509KeyPair(acmeCertPath, acmeKeyPath)
	if err != nil || len(pair.Certificate) == 0 {
		return
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return
	}
	if time.Now().After(leaf.NotAfter.Add(-24 * time.Hour)) {
		return
	}
	if cm.domain != "" && leaf.VerifyHostname(cm.domain) != nil {
		return
	}
	cm.mu.Lock()
	cm.certPath = acmeCertPath
	cm.keyPath = acmeKeyPath
	cm.lastExportedLeaf = append([]byte(nil), pair.Certificate[0]...)
	cm.mu.Unlock()
}

// HasACME reports whether automated Let's Encrypt / ACME certificates are active for a domain.
func (cm *CertManager) HasACME() bool {
	return cm.acmeMgr != nil && cm.domain != ""
}

// Domain returns the configured ACME domain, if any.
func (cm *CertManager) Domain() string {
	return cm.domain
}

// CertFiles returns on-disk PEM paths (cert, key) usable by sing-box Hysteria2 TLS config.
// When ACME has already issued a valid certificate, it exports the latest leaf+chain to disk for seamless reuse.
func (cm *CertManager) CertFiles() (certPath, keyPath string) {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.certPath, cm.keyPath
}

// HTTPHandler wraps an HTTP handler with ACME HTTP-01 challenge handling (for port 80).
func (cm *CertManager) HTTPHandler(fallback http.Handler) http.Handler {
	if cm.acmeMgr != nil {
		return cm.acmeMgr.HTTPHandler(fallback)
	}
	if fallback != nil {
		return fallback
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "HTTPS required", http.StatusUpgradeRequired)
	})
}

// TLSConfig returns a hardened *tls.Config shared by the HTTPS control panel.
func (cm *CertManager) TLSConfig() *tls.Config {
	cfg := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: cm.GetCertificate,
	}
	if cm.acmeMgr != nil {
		cfg.NextProtos = append([]string{"h2", "http/1.1"}, cm.acmeMgr.TLSConfig().NextProtos...)
	}
	return cfg
}

// GetCertificate serves the ACME certificate when matching the configured domain, falling back
// cleanly to the persistent self-signed certificate for IP/reverse-proxy access.
func (cm *CertManager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if cm.acmeMgr != nil && hello != nil && strings.EqualFold(strings.TrimSpace(hello.ServerName), cm.domain) {
		cert, err := cm.acmeMgr.GetCertificate(hello)
		if err == nil && cert != nil {
			// Best-effort sync to disk so Hysteria2 can share the exact same valid ACME certificate.
			cm.exportCertIfNew(cert)
			return cert, nil
		}
	}
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	if cm.selfCert == nil {
		return nil, errors.New("no TLS certificate available")
	}
	return cm.selfCert, nil
}

func (cm *CertManager) exportCertIfNew(cert *tls.Certificate) {
	if cert == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return
	}
	leafDER := cert.Certificate[0]
	cm.mu.RLock()
	same := len(cm.lastExportedLeaf) > 0 && bytes.Equal(cm.lastExportedLeaf, leafDER)
	cm.mu.RUnlock()
	if same {
		return
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return
	}
	var certPEM []byte
	for _, der := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	acmeCertPath := filepath.Join(cm.dataDir, "acme-shared.crt")
	acmeKeyPath := filepath.Join(cm.dataDir, "acme-shared.key")
	if os.WriteFile(acmeCertPath, certPEM, 0o600) == nil && os.WriteFile(acmeKeyPath, keyPEM, 0o600) == nil {
		cm.mu.Lock()
		cm.certPath = acmeCertPath
		cm.keyPath = acmeKeyPath
		cm.lastExportedLeaf = append([]byte(nil), leafDER...)
		cb := cm.onCertUpdated
		cm.mu.Unlock()
		if cb != nil {
			go cb()
		}
	}
}

func (cm *CertManager) ensureSelfSigned() error {
	if cert, err := tls.LoadX509KeyPair(cm.certPath, cm.keyPath); err == nil {
		if len(cert.Certificate) > 0 {
			if parsed, perr := x509.ParseCertificate(cert.Certificate[0]); perr == nil && time.Now().Before(parsed.NotAfter.Add(-7*24*time.Hour)) {
				cm.selfCert = &cert
				return nil
			}
		}
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate ecdsa key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "aimili-gateway-v2",
			Organization: []string{"Aimili Gateway"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(3 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost", "aimili-gateway.local"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	for _, host := range []string{cm.domain, cm.publicHost} {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if ip := net.ParseIP(host); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, host)
		}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return fmt.Errorf("create self-signed cert: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return fmt.Errorf("marshal ecdsa key: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(cm.certPath, certPEM, 0o600); err != nil {
		return fmt.Errorf("write cert file: %w", err)
	}
	if err := os.WriteFile(cm.keyPath, keyPEM, 0o600); err != nil {
		return fmt.Errorf("write key file: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	cm.selfCert = &pair
	return nil
}
