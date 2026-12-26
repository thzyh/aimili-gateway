package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestVersionCompareAndAssetMatch(t *testing.T) {
	if !isNewerVersion("v2.1.0", "v2.2.0") {
		t.Fatal("expected v2.2.0 > v2.1.0")
	}
	if !isNewerVersion("v2.1.0-dev", "v2.1.0") {
		t.Fatal("expected release v2.1.0 > v2.1.0-dev")
	}
	if isNewerVersion("v2.1.0", "v2.1.0") {
		t.Fatal("expected equal versions to return false")
	}
	if isNewerVersion("v2.2.0", "v2.1.9") {
		t.Fatal("expected older version to return false")
	}

	assets := []githubAsset{
		{Name: "aimili-gateway-linux-amd64", Size: 20000000},
		{Name: "aimili-gateway-linux-amd64.sha256", Size: 100},
		{Name: "aimili-gateway-darwin-arm64", Size: 20000000},
	}
	bin, ck := matchReleaseAssets(assets, "linux", "amd64")
	if bin == nil || bin.Name != "aimili-gateway-linux-amd64" {
		t.Fatalf("unexpected bin match: %+v", bin)
	}
	if ck == nil || ck.Name != "aimili-gateway-linux-amd64.sha256" {
		t.Fatalf("unexpected checksum match: %+v", ck)
	}
}

func TestUpdaterCheckAgainstMockGitHub(t *testing.T) {
	payload := make([]byte, 200*1024)
	copy(payload, []byte{0x7f, 'E', 'L', 'F'})
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	assetName := "aimili-gateway-" + runtime.GOOS + "-" + runtime.GOARCH
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/test/repo/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v2.3.0",
				Name:    "Release v2.3.0",
				Body:    "- 性能提升\n- 修复问题",
				HTMLURL: "https://github.com/test/repo/releases/tag/v2.3.0",
				Assets: []githubAsset{
					{Name: assetName, Size: int64(len(payload)), BrowserDownloadURL: srv.URL + "/dl/bin"},
					{Name: "checksums.sha256", Size: 80, BrowserDownloadURL: srv.URL + "/dl/sha"},
				},
			})
		case "/dl/sha":
			_, _ = w.Write([]byte(hexSum + "  " + assetName + "\n"))
		case "/dl/bin":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	binPath := filepath.Join(dir, "aimili-gateway-v2")
	_ = os.WriteFile(binPath, []byte("old-binary"), 0o755)

	mgr := NewManager(Options{
		Info:       BuildInfo{Version: "v2.1.0", Commit: "abc1234", BuildTime: "2026-12-24"},
		Repo:       "test/repo",
		APIBase:    srv.URL,
		BinaryPath: binPath,
	})
	st, err := mgr.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !st.HasUpdate || st.LatestVersion != "v2.3.0" || !st.HasChecksum || !st.Writable {
		t.Fatalf("unexpected check status: %+v", st)
	}
}

func TestUpdaterRejectsMissingChecksumAndClearsCacheOnRepoChange(t *testing.T) {
	assetName := "aimili-gateway-" + runtime.GOOS + "-" + runtime.GOARCH
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/test/nocksum/releases/latest" {
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v2.9.0",
				Name:    "Release without checksum",
				Assets: []githubAsset{
					{Name: assetName, Size: 200000, BrowserDownloadURL: srv.URL + "/dl/bin"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dir := t.TempDir()
	binPath := filepath.Join(dir, "aimili-gateway-v2")
	_ = os.WriteFile(binPath, []byte("old-binary"), 0o755)

	mgr := NewManager(Options{
		Info:       BuildInfo{Version: "v2.6.0", Commit: "abc1234", BuildTime: "2026-12-26"},
		Repo:       "test/nocksum",
		APIBase:    srv.URL,
		BinaryPath: binPath,
	})
	if _, err := mgr.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if _, err := mgr.Apply(context.Background()); err == nil {
		t.Fatal("expected Apply to reject release missing SHA256SUMS")
	}

	// Changing repo must clear previously cached release metadata.
	mgr.UpdateConfig("test/other-repo", "")
	st := mgr.Status()
	if st.LatestVersion != "" || st.HasUpdate || st.AssetName != "" {
		t.Fatalf("expected cached release cleared on repo change, got %+v", st)
	}
}
