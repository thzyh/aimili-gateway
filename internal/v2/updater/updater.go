package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// BuildInfo holds compile-time metadata injected via -ldflags.
type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

// Status describes the current update check state and rollback availability.
type Status struct {
	CurrentVersion string     `json:"current_version"`
	CurrentCommit  string     `json:"current_commit"`
	BuildTime      string     `json:"build_time"`
	Repo           string     `json:"repo"`
	HasToken       bool       `json:"has_token"`
	BinaryPath     string     `json:"binary_path"`
	Writable       bool       `json:"writable"`
	WritableNote   string     `json:"writable_note,omitempty"`
	Checking       bool       `json:"checking"`
	Updating       bool       `json:"updating"`
	LastCheckedAt  *time.Time `json:"last_checked_at,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
	HasUpdate      bool       `json:"has_update"`
	LatestVersion  string     `json:"latest_version,omitempty"`
	ReleaseName    string     `json:"release_name,omitempty"`
	ReleaseNotes   string     `json:"release_notes,omitempty"`
	PublishedAt    string     `json:"published_at,omitempty"`
	ReleaseURL     string     `json:"release_url,omitempty"`
	AssetName      string     `json:"asset_name,omitempty"`
	AssetSize      int64      `json:"asset_size,omitempty"`
	HasChecksum    bool       `json:"has_checksum"`
	CanRollback    bool       `json:"can_rollback"`
	PrevVersion    string     `json:"prev_version,omitempty"`
}

type prevMeta struct {
	Version   string    `json:"version"`
	Commit    string    `json:"commit"`
	SavedAt   time.Time `json:"saved_at"`
	BackupExe string    `json:"backup_exe"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Body        string        `json:"body"`
	HTMLURL     string        `json:"html_url"`
	PublishedAt string        `json:"published_at"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	URL                string `json:"url"`
}

// Manager performs zero-root GitHub Release checking, SHA256/ELF/--version verified self-update,
// and one-click rollback for the single gateway binary.
type Manager struct {
	info        BuildInfo
	apiBase     string // defaults to https://api.github.com (overridable in unit tests)
	client      *http.Client
	onRestart   func()
	onEvent     func(severity, phase, message string)
	binaryPath  string

	mu            sync.RWMutex
	repo          string
	token         string
	checking      bool
	updating      bool
	lastCheckedAt *time.Time
	lastError     string
	latest        *githubRelease
	asset         *githubAsset
	checksumAsset *githubAsset
}

// Options configures the single-binary updater.
type Options struct {
	Info       BuildInfo
	Repo       string
	Token      string
	BinaryPath string // optional override (defaults to os.Executable())
	APIBase    string // optional override for tests
	HTTPClient *http.Client
	OnRestart  func()
	OnEvent    func(severity, phase, message string)
}

func NewManager(opts Options) *Manager {
	if strings.TrimSpace(opts.Info.Version) == "" {
		opts.Info.Version = "v2.0.0-dev"
	}
	if strings.TrimSpace(opts.Repo) == "" {
		opts.Repo = "thzyh/aimili-gateway"
	}
	if strings.TrimSpace(opts.APIBase) == "" {
		opts.APIBase = "https://api.github.com"
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 60 * time.Second}
	}
	binPath := strings.TrimSpace(opts.BinaryPath)
	if binPath == "" {
		if exe, err := os.Executable(); err == nil {
			if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
				binPath = resolved
			} else {
				binPath = exe
			}
		}
	}
	return &Manager{
		info:       opts.Info,
		apiBase:    strings.TrimRight(opts.APIBase, "/"),
		client:     opts.HTTPClient,
		onRestart:  opts.OnRestart,
		onEvent:    opts.OnEvent,
		binaryPath: binPath,
		repo:       strings.TrimSpace(opts.Repo),
		token:      strings.TrimSpace(opts.Token),
	}
}

// UpdateConfig updates the target GitHub repo and optional read-only access token.
// Changing the target repository clears previously cached release metadata.
func (m *Manager) UpdateConfig(repo, token string) {
	m.mu.Lock()
	nextRepo := strings.TrimSpace(repo)
	if nextRepo != "" && nextRepo != m.repo {
		m.repo = nextRepo
		m.latest = nil
		m.asset = nil
		m.checksumAsset = nil
		m.lastError = ""
	}
	m.token = strings.TrimSpace(token)
	m.mu.Unlock()
}

func (m *Manager) prevPath() string {
	if m.binaryPath == "" {
		return ""
	}
	return m.binaryPath + ".prev"
}

func (m *Manager) prevMetaPath() string {
	if m.binaryPath == "" {
		return ""
	}
	return m.binaryPath + ".prev.json"
}

func (m *Manager) checkWritable() (bool, string) {
	if m.binaryPath == "" {
		return false, "未能定位当前二进制路径"
	}
	dir := filepath.Dir(m.binaryPath)
	f, err := os.CreateTemp(dir, ".agw-write-check-*")
	if err != nil {
		return false, fmt.Sprintf("目录 %s 不可写（零 root 自更新需将该目录属主设为运行用户）", dir)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true, ""
}

func (m *Manager) readPrevMeta() (prevMeta, bool) {
	if m.prevPath() == "" {
		return prevMeta{}, false
	}
	if _, err := os.Stat(m.prevPath()); err != nil {
		return prevMeta{}, false
	}
	raw, err := os.ReadFile(m.prevMetaPath())
	if err != nil {
		return prevMeta{BackupExe: m.prevPath()}, true
	}
	var meta prevMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return prevMeta{BackupExe: m.prevPath()}, true
	}
	return meta, true
}

// Status returns a read-only snapshot of update and rollback state.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()

	writable, note := m.checkWritable()
	prev, canRollback := m.readPrevMeta()

	st := Status{
		CurrentVersion: m.info.Version,
		CurrentCommit:  m.info.Commit,
		BuildTime:      m.info.BuildTime,
		Repo:           m.repo,
		HasToken:       m.token != "",
		BinaryPath:     m.binaryPath,
		Writable:       writable,
		WritableNote:   note,
		Checking:       m.checking,
		Updating:       m.updating,
		LastCheckedAt:  m.lastCheckedAt,
		LastError:      m.lastError,
		CanRollback:    canRollback,
		PrevVersion:    prev.Version,
	}
	if m.latest != nil {
		st.LatestVersion = m.latest.TagName
		st.ReleaseName = m.latest.Name
		st.ReleaseNotes = m.latest.Body
		st.PublishedAt = m.latest.PublishedAt
		st.ReleaseURL = m.latest.HTMLURL
		st.HasUpdate = isNewerVersion(m.info.Version, m.latest.TagName)
	}
	if m.asset != nil {
		st.AssetName = m.asset.Name
		st.AssetSize = m.asset.Size
	}
	if m.checksumAsset != nil {
		st.HasChecksum = true
	}
	return st
}

// Check queries GitHub Releases API for the latest compatible binary release.
func (m *Manager) Check(ctx context.Context) (Status, error) {
	m.mu.Lock()
	if m.checking || m.updating {
		m.mu.Unlock()
		return m.Status(), errors.New("正在检查或执行更新，请稍候")
	}
	m.checking = true
	repo := m.repo
	token := m.token
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.checking = false
		m.mu.Unlock()
	}()

	reqURL := fmt.Sprintf("%s/repos/%s/releases/latest", m.apiBase, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return m.recordCheckErr(err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "aimili-gateway-updater")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := m.client.Do(req)
	if err != nil {
		return m.recordCheckErr(fmt.Errorf("连接 GitHub 失败：%w", err))
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		msg := fmt.Sprintf("仓库 %s 暂无已发布的 Release（私有仓库请在下方配置只读 GitHub Token）", repo)
		return m.recordCheckErr(errors.New(msg))
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return m.recordCheckErr(errors.New("GitHub API 鉴权失败或触发速率限制，请检查 Token 权限"))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return m.recordCheckErr(fmt.Errorf("GitHub API 返回异常状态 HTTP %d", resp.StatusCode))
	}

	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return m.recordCheckErr(fmt.Errorf("解析 Release 信息失败：%w", err))
	}

	asset, cksum := matchReleaseAssets(rel.Assets, runtime.GOOS, runtime.GOARCH)
	now := time.Now().UTC()

	m.mu.Lock()
	m.latest = &rel
	m.asset = asset
	m.checksumAsset = cksum
	m.lastCheckedAt = &now
	m.lastError = ""
	m.mu.Unlock()

	st := m.Status()
	if m.onEvent != nil {
		if st.HasUpdate {
			m.onEvent("info", "检查更新", fmt.Sprintf("发现新版本 %s（当前 %s）", st.LatestVersion, st.CurrentVersion))
		} else {
			m.onEvent("info", "检查更新", fmt.Sprintf("当前已是最新版本 %s", st.CurrentVersion))
		}
	}
	return st, nil
}

func (m *Manager) recordCheckErr(err error) (Status, error) {
	now := time.Now().UTC()
	m.mu.Lock()
	m.lastCheckedAt = &now
	m.lastError = err.Error()
	m.mu.Unlock()
	return m.Status(), err
}

// Apply downloads, verifies (ELF + optional SHA256 + --version smoke check), backs up,
// atomically replaces the current binary, and schedules a graceful restart.
func (m *Manager) Apply(ctx context.Context) (Status, error) {
	m.mu.Lock()
	if m.updating {
		m.mu.Unlock()
		return m.Status(), errors.New("已有更新任务正在执行")
	}
	if m.latest == nil || m.asset == nil {
		m.mu.Unlock()
		return m.Status(), errors.New("未找到可安装的发布资产，请先点击「检查更新」")
	}
	if ok, note := m.checkWritable(); !ok {
		m.mu.Unlock()
		return m.Status(), errors.New(note)
	}
	m.updating = true
	asset := *m.asset
	cksum := m.checksumAsset
	latestVer := m.latest.TagName
	token := m.token
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.updating = false
		m.mu.Unlock()
	}()

	if cksum == nil {
		return m.Status(), errors.New("目标发布版本缺少 SHA256SUMS 校验文件，已拒绝无校验升级")
	}
	expectedSHA, err := m.fetchExpectedSHA256(ctx, *cksum, asset.Name, token)
	if err != nil {
		return m.Status(), fmt.Errorf("获取 SHA256 校验文件失败：%w", err)
	}
	if strings.TrimSpace(expectedSHA) == "" {
		return m.Status(), errors.New("SHA256SUMS 未包含目标二进制校验值，已拒绝升级")
	}

	dir := filepath.Dir(m.binaryPath)
	tmpFile, err := os.CreateTemp(dir, ".agw-update-*.bin")
	if err != nil {
		return m.Status(), fmt.Errorf("创建临时升级文件失败：%w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		_ = tmpFile.Close()
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	actualSHA, written, err := m.downloadAsset(ctx, asset, token, tmpFile)
	if err != nil {
		return m.Status(), fmt.Errorf("下载升级包失败：%w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return m.Status(), err
	}
	if written < 1024*100 {
		return m.Status(), fmt.Errorf("下载文件体积异常偏小 (%d bytes)，已中止替换", written)
	}
	if expectedSHA != "" && !strings.EqualFold(actualSHA, expectedSHA) {
		return m.Status(), fmt.Errorf("SHA256 校验不匹配（期望 %s，实际 %s），已中止替换", expectedSHA[:12], actualSHA[:12])
	}
	if runtime.GOOS == "linux" {
		if err := verifyELFHeader(tmpPath); err != nil {
			return m.Status(), err
		}
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return m.Status(), err
	}

	// Smoke-test the downloaded binary and verify reported version matches target release tag.
	smokeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	out, err := exec.CommandContext(smokeCtx, tmpPath, "--version").CombinedOutput()
	cancel()
	if err != nil {
		return m.Status(), fmt.Errorf("新版本冒烟自检失败（%v）：%s", err, strings.TrimSpace(string(out)))
	}
	smokeText := strings.TrimSpace(string(out))
	wantVer := strings.TrimPrefix(strings.TrimSpace(latestVer), "v")
	if wantVer != "" && !strings.Contains(smokeText, wantVer) {
		return m.Status(), fmt.Errorf("新版本自检版本不匹配：期望包含 %s，实际输出 %q", latestVer, smokeText)
	}

	// Backup current binary for one-click rollback.
	if err := copyFileAtomic(m.binaryPath, m.prevPath(), 0o755); err != nil {
		return m.Status(), fmt.Errorf("备份当前版本失败：%w", err)
	}
	metaBytes, _ := json.MarshalIndent(prevMeta{
		Version:   m.info.Version,
		Commit:    m.info.Commit,
		SavedAt:   time.Now().UTC(),
		BackupExe: m.prevPath(),
	}, "", "  ")
	_ = os.WriteFile(m.prevMetaPath(), metaBytes, 0o600)

	// Atomic replace on Unix; on Linux replacing a running executable via rename is safe and standard.
	if err := os.Rename(tmpPath, m.binaryPath); err != nil {
		return m.Status(), fmt.Errorf("原子替换二进制失败：%w", err)
	}
	cleanupTmp = false

	if m.onEvent != nil {
		m.onEvent("success", "在线升级", fmt.Sprintf("已安装 %s（SHA256 校验通过），即将自动重启生效", latestVer))
	}
	if m.onRestart != nil {
		go func() {
			time.Sleep(800 * time.Millisecond)
			m.onRestart()
		}()
	}
	return m.Status(), nil
}

// Rollback restores the backed-up previous binary and triggers a graceful restart.
func (m *Manager) Rollback(ctx context.Context) (Status, error) {
	m.mu.Lock()
	if m.updating {
		m.mu.Unlock()
		return m.Status(), errors.New("正在执行更新操作，请稍候")
	}
	if ok, note := m.checkWritable(); !ok {
		m.mu.Unlock()
		return m.Status(), errors.New(note)
	}
	m.updating = true
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.updating = false
		m.mu.Unlock()
	}()

	meta, ok := m.readPrevMeta()
	if !ok {
		return m.Status(), errors.New("未找到可回滚的上一版本备份")
	}

	smokeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	out, err := exec.CommandContext(smokeCtx, m.prevPath(), "--version").CombinedOutput()
	cancel()
	if err != nil {
		return m.Status(), fmt.Errorf("备份版本冒烟校验失败（%v）：%s", err, strings.TrimSpace(string(out)))
	}

	tmpPath := m.binaryPath + ".rollback.tmp"
	if err := copyFileAtomic(m.prevPath(), tmpPath, 0o755); err != nil {
		return m.Status(), fmt.Errorf("准备回滚文件失败：%w", err)
	}
	if err := os.Rename(tmpPath, m.binaryPath); err != nil {
		_ = os.Remove(tmpPath)
		return m.Status(), fmt.Errorf("执行回滚替换失败：%w", err)
	}

	if m.onEvent != nil {
		ver := meta.Version
		if ver == "" {
			ver = "上一版本"
		}
		m.onEvent("warning", "版本回滚", fmt.Sprintf("已回滚至 %s，即将自动重启生效", ver))
	}
	if m.onRestart != nil {
		go func() {
			time.Sleep(800 * time.Millisecond)
			m.onRestart()
		}()
	}
	return m.Status(), nil
}

func (m *Manager) downloadAsset(ctx context.Context, asset githubAsset, token string, dst io.Writer) (string, int64, error) {
	dlURL := asset.BrowserDownloadURL
	if token != "" && asset.URL != "" {
		dlURL = asset.URL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", "aimili-gateway-updater")
	if token != "" && asset.URL != "" {
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/octet-stream")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(resp.Body, 128<<20))
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (m *Manager) fetchExpectedSHA256(ctx context.Context, asset githubAsset, targetName, token string) (string, error) {
	var buf strings.Builder
	_, _, err := m.downloadAsset(ctx, asset, token, &buf)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 1 && len(fields[0]) == 64 {
			return fields[0], nil
		}
		if len(fields) >= 2 && len(fields[0]) == 64 {
			name := strings.TrimPrefix(fields[1], "*")
			if name == targetName || filepath.Base(name) == targetName {
				return fields[0], nil
			}
		}
	}
	return "", errors.New("校验文件中未匹配到对应资产的 SHA256")
}

func matchReleaseAssets(assets []githubAsset, goos, goarch string) (*githubAsset, *githubAsset) {
	wantOS := strings.ToLower(goos)
	wantArch := strings.ToLower(goarch)
	var binAsset, cksumAsset *githubAsset
	for i := range assets {
		name := strings.ToLower(assets[i].Name)
		if strings.HasSuffix(name, ".sha256") || strings.Contains(name, "checksum") || strings.Contains(name, "sha256sums") {
			if cksumAsset == nil || strings.Contains(name, wantArch) {
				a := assets[i]
				cksumAsset = &a
			}
			continue
		}
		if strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".deb") {
			continue
		}
		if strings.Contains(name, wantOS) && strings.Contains(name, wantArch) {
			a := assets[i]
			binAsset = &a
		}
	}
	return binAsset, cksumAsset
}

func verifyELFHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return errors.New("读取二进制头部失败")
	}
	if hdr[0] != 0x7f || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return errors.New("下载文件不是有效的 Linux ELF 可执行文件，已中止替换")
	}
	return nil
}

func copyFileAtomic(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func isNewerVersion(current, latest string) bool {
	c := strings.TrimPrefix(strings.TrimSpace(current), "v")
	l := strings.TrimPrefix(strings.TrimSpace(latest), "v")
	if l == "" || c == l {
		return false
	}
	// Strip pre-release suffix for numeric comparison.
	cMain := strings.SplitN(c, "-", 2)[0]
	lMain := strings.SplitN(l, "-", 2)[0]
	cParts := strings.Split(cMain, ".")
	lParts := strings.Split(lMain, ".")
	for i := 0; i < 3; i++ {
		var cv, lv int
		if i < len(cParts) {
			fmt.Sscanf(cParts[i], "%d", &cv)
		}
		if i < len(lParts) {
			fmt.Sscanf(lParts[i], "%d", &lv)
		}
		if lv > cv {
			return true
		}
		if lv < cv {
			return false
		}
	}
	// Same numeric version: release is newer than -dev pre-release.
	return strings.Contains(c, "-") && !strings.Contains(l, "-")
}
