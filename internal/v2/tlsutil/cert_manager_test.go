package tlsutil

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	// IP access without matching SNI cleanly falls back to self-signed cert.
	c, err := cm.GetCertificate(&tls.ClientHelloInfo{ServerName: ""})
	if err != nil || c == nil {
		t.Fatalf("expected fallback cert on empty SNI, got err=%v", err)
	}

	// Simulate an already-exported valid ACME cert on disk and verify restart hydrates it immediately.
	selfCertPath, selfKeyPath := cm.CertFiles()
	certBytes, err := os.ReadFile(selfCertPath)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := os.ReadFile(selfKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	certDir := filepath.Join(dir, "certs")
	if err := os.WriteFile(filepath.Join(certDir, "acme-shared.crt"), certBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "acme-shared.key"), keyBytes, 0o600); err != nil {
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
