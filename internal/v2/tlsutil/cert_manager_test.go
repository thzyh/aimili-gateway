package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeLoopbackConn struct{ net.Conn }

func (fakeLoopbackConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 54321}
}

func TestCertManagerSelfSignedPersistenceAndReuse(t *testing.T) {
	dir := t.TempDir()
	cm1, err := NewCertManager(dir, "", "203.0.113.10")
	if err != nil {
		t.Fatalf("NewCertManager failed: %v", err)
	}
	if cm1.HasACME() {
		t.Fatal("expected HasACME=false when domain is empty")
	}
	certPath1, keyPath1 := cm1.CertFiles()
	if _, err := os.Stat(certPath1); err != nil {
		t.Fatalf("missing cert file: %v", err)
	}
	if _, err := os.Stat(keyPath1); err != nil {
		t.Fatalf("missing key file: %v", err)
	}

	c1, err := cm1.GetCertificate(&tls.ClientHelloInfo{ServerName: "localhost"})
	if err != nil || c1 == nil || len(c1.Certificate) == 0 {
		t.Fatalf("GetCertificate failed: %v", err)
	}

	// Re-opening from the same data dir must reuse the persisted cert rather than rotating it.
	cm2, err := NewCertManager(dir, "", "203.0.113.10")
	if err != nil {
		t.Fatalf("second NewCertManager failed: %v", err)
	}
	c2, err := cm2.GetCertificate(&tls.ClientHelloInfo{ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	if string(c1.Certificate[0]) != string(c2.Certificate[0]) {
		t.Fatal("expected persisted self-signed certificate to be reused across restarts")
	}
}

func TestCertManagerACMEModeConfigured(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewCertManager(dir, "vpn.example.com", "203.0.113.10")
	if err != nil {
		t.Fatalf("NewCertManager with domain failed: %v", err)
	}
	if !cm.HasACME() || cm.Domain() != "vpn.example.com" {
		t.Fatalf("expected ACME enabled for vpn.example.com, got has=%v domain=%q", cm.HasACME(), cm.Domain())
	}
	// Public bare-IP (empty SNI) and unknown domains MUST be rejected at TLS handshake when a domain is configured.
	if c, err := cm.GetCertificate(&tls.ClientHelloInfo{ServerName: ""}); err == nil || c != nil {
		t.Fatalf("expected public empty SNI (bare IP) to be rejected when domain is configured, got cert=%v err=%v", c != nil, err)
	}
	if c, err := cm.GetCertificate(&tls.ClientHelloInfo{ServerName: "scanner.evil.test"}); err == nil || c != nil {
		t.Fatalf("expected unknown SNI to be rejected when domain is configured")
	}
	// Local loopback health probes (e.g. curl https://127.0.0.1/healthz) must still work cleanly.
	if c, err := cm.GetCertificate(&tls.ClientHelloInfo{ServerName: "", Conn: fakeLoopbackConn{}}); err != nil || c == nil {
		t.Fatalf("expected loopback probe to succeed with fallback cert, got err=%v", err)
	}
	// Configured Cloudflare CDN origin domain must be permitted for /ws/ reverse-proxy.
	cm.UpdateDomains("vpn.example.com", "cdn.example.com")
	if c, err := cm.GetCertificate(&tls.ClientHelloInfo{ServerName: "cdn.example.com"}); err != nil || c == nil {
		t.Fatalf("expected configured CF origin domain to succeed, got err=%v", err)
	}

	// Verify fallback self-signed cert does NOT leak the configured panel domain in its SANs.
	selfCertPath, _ := cm.CertFiles()
	selfPEM, err := os.ReadFile(selfCertPath)
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode(selfPEM)
	parsedSelf, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if parsedSelf.VerifyHostname("vpn.example.com") == nil {
		t.Fatalf("fallback self-signed cert must not embed configured panel domain SAN")
	}

	// Simulate an already-exported valid ACME cert for vpn.example.com on disk and verify restart hydrates it immediately.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "vpn.example.com"},
		DNSNames:     []string{"vpn.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(30 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(dir, "certs")
	if err := os.WriteFile(filepath.Join(certDir, "acme-shared.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "acme-shared.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	cmRestart, err := NewCertManager(dir, "vpn.example.com", "203.0.113.10")
	if err != nil {
		t.Fatalf("restart NewCertManager failed: %v", err)
	}
	gotCert, gotKey := cmRestart.CertFiles()
	if !strings.HasSuffix(gotCert, "acme-shared.crt") || !strings.HasSuffix(gotKey, "acme-shared.key") {
		t.Fatalf("expected boot CertFiles() to immediately hydrate acme-shared cert/key, got %q / %q", gotCert, gotKey)
	}
}
