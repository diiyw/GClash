package core

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// ReleaseAPI is the endpoint that lists the available mihomo builds.
const ReleaseAPI = "https://api.github.com/repos/MetaCubeX/mihomo/releases/latest"

// ReleaseAPIEnv overrides the release endpoint, which lets a mirror or a test
// server stand in for GitHub.
const ReleaseAPIEnv = "GCLASH_RELEASE_API"

// asset is one downloadable file of a release.
type asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// release is the subset of the GitHub release document GClash needs.
type release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []asset `json:"assets"`
}

// InstallState is what the UI renders while the core is being fetched.
type InstallState struct {
	Active   bool
	Stage    string
	Percent  float64
	Version  string
	Message  string
	Failed   bool
	Finished bool
	// Reused is set when an already installed core of the same version was
	// kept instead of downloading it again.
	Reused bool
}

// Installer downloads a mihomo build matching this platform into the app data
// directory, which is the first place ResolveBinary looks.
type Installer struct {
	mu       sync.Mutex
	dir      string
	client   *http.Client
	apiURL   string
	state    InstallState
	done     chan struct{}
	running  bool
	finished bool
}

// NewInstaller prepares an installer that writes into dir.
func NewInstaller(dir string) *Installer {
	apiURL := strings.TrimSpace(os.Getenv(ReleaseAPIEnv))
	if apiURL == "" {
		apiURL = ReleaseAPI
	}
	return &Installer{
		dir:    dir,
		apiURL: apiURL,
		client: &http.Client{
			Timeout: 10 * time.Minute,
			// Honor HTTP_PROXY/HTTPS_PROXY but not the desktop proxy
			// settings: those may point at the very core that is not
			// installed yet.
			Transport: &http.Transport{Proxy: http.ProxyFromEnvironment},
		},
	}
}

// BinaryPath reports where the installed core is written.
func (i *Installer) BinaryPath() string {
	name := "mihomo"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(i.dir, name)
}

// Status reports the current install progress.
func (i *Installer) Status() InstallState {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.state
}

// Running reports whether an install is in flight.
func (i *Installer) Running() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.running
}

func (i *Installer) setStage(stage string, percent float64, message string) {
	i.mu.Lock()
	i.state.Stage = stage
	i.state.Percent = percent
	if message != "" {
		i.state.Message = message
	}
	i.mu.Unlock()
}

// attempt runs fn up to tries times, which covers the transient network errors
// that a GitHub download regularly hits.
func attempt(tries int, fn func() error) error {
	var err error
	for try := 0; try < tries; try++ {
		if err = fn(); err == nil {
			return nil
		}
		time.Sleep(time.Duration(try+1) * time.Second)
	}
	return err
}

// Start begins installing in the background. It returns false when an install
// is already running so a repeated click cannot start a second download.
func (i *Installer) Start(ctx context.Context) bool {
	i.mu.Lock()
	if i.running {
		i.mu.Unlock()
		return false
	}
	i.running = true
	i.finished = false
	i.state = InstallState{Active: true, Stage: "检查版本"}
	done := make(chan struct{})
	i.done = done
	i.mu.Unlock()

	go func() {
		defer close(done)
		version, err := i.install(ctx)
		i.mu.Lock()
		i.running = false
		i.finished = true
		i.state.Active = false
		i.state.Finished = err == nil
		i.state.Failed = err != nil
		if err != nil {
			i.state.Stage = "失败"
			i.state.Message = err.Error()
		} else {
			i.state.Stage = "完成"
			i.state.Percent = 100
			i.state.Version = version
			i.state.Message = "已安装 mihomo " + version
		}
		i.mu.Unlock()
	}()
	return true
}

// Wait blocks until the running install finishes.
func (i *Installer) Wait(ctx context.Context) error {
	i.mu.Lock()
	done := i.done
	i.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// platform describes the current build target, using the mihomo asset names.
type platform struct {
	goos   string
	goarch string
	goarm  string
}

// currentPlatform reports the running platform; GOARM only exists on arm builds.
func currentPlatform() platform {
	return platform{goos: runtime.GOOS, goarch: runtime.GOARCH, goarm: goarm}
}

// install runs the whole download, extract and verify sequence.
func (i *Installer) install(ctx context.Context) (string, error) {
	var release release
	if err := attempt(3, func() error {
		var err error
		release, err = i.latest(ctx)
		return err
	}); err != nil {
		return "", err
	}
	version := release.Tag
	choice, err := pickAsset(release.Assets, currentPlatform())
	if err != nil {
		return "", err
	}
	// An existing build of the same version is left alone: re-downloading
	// twenty megabytes to overwrite an identical file helps nobody.
	if installed, ok := i.installedVersion(); ok && sameVersion(installed, version) {
		i.mu.Lock()
		i.state.Version = version
		i.state.Reused = true
		i.state.Percent = 100
		i.mu.Unlock()
		i.setStage("已安装", 100, "内核 "+version+" 已存在，跳过下载")
		return version, nil
	}
	i.mu.Lock()
	i.state.Version = release.Tag
	i.state.Message = "准备下载 " + choice.Name
	i.mu.Unlock()
	i.setStage("下载内核", 0, choice.Name)
	var archive string
	if err := attempt(3, func() error {
		var err error
		archive, err = i.download(ctx, choice)
		return err
	}); err != nil {
		return "", err
	}
	defer os.Remove(archive)
	i.setStage("解压", 70, choice.Name)
	binary, err := extractBinary(archive, i.BinaryPath())
	if err != nil {
		return "", err
	}
	i.setStage("校验", 90, binary)
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := CoreVersion(probe, binary); err != nil {
		_ = os.Remove(binary)
		return "", fmt.Errorf("下载的内核无法运行：%w", err)
	}
	return version, nil
}

// installedVersion reports the version of the core already on disk, if any.
func (i *Installer) installedVersion() (string, bool) {
	binary := i.BinaryPath()
	if info, err := os.Stat(binary); err != nil || info.IsDir() {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	version, err := CoreVersion(ctx, binary)
	if err != nil {
		return "", false
	}
	return version, true
}

// sameVersion compares tags, tolerating a missing "v" prefix on either side.
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "v") == strings.TrimPrefix(strings.TrimSpace(b), "v")
}

// latest fetches the release document.
func (i *Installer) latest(ctx context.Context) (release, error) {
	return fetchRelease(ctx, i.client, i.apiURL, "mihomo")
}

func fetchRelease(ctx context.Context, client *http.Client, url, name string) (release, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return release{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("Cache-Control", "no-cache")
	request.Header.Set("User-Agent", "GClash")
	response, err := client.Do(request)
	if err != nil {
		return release{}, fmt.Errorf("无法获取 %s 版本信息：%w", name, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return release{}, fmt.Errorf("无法获取 %s 版本信息：HTTP %d", name, response.StatusCode)
	}
	var document release
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&document); err != nil {
		return release{}, fmt.Errorf("无法解析版本信息：%w", err)
	}
	if document.Tag == "" || len(document.Assets) == 0 {
		return release{}, fmt.Errorf("版本信息里没有可下载的文件")
	}
	return document, nil
}

// download saves the archive to a temporary file and reports progress.
func (i *Installer) download(ctx context.Context, choice asset) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, choice.URL, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("User-Agent", "GClash")
	response, err := i.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("下载失败：%w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载失败：HTTP %d", response.StatusCode)
	}
	if err := os.MkdirAll(i.dir, 0o755); err != nil {
		return "", err
	}
	// extractBinary selects the unpacker by the downloaded file's extension.
	file, err := os.CreateTemp(i.dir, "mihomo-download-*"+filepath.Ext(choice.Name))
	if err != nil {
		return "", err
	}
	total := response.ContentLength
	if total <= 0 {
		total = choice.Size
	}
	written := int64(0)
	buffer := make([]byte, 256<<10)
	for {
		read, readErr := response.Body.Read(buffer)
		if read > 0 {
			if _, err := file.Write(buffer[:read]); err != nil {
				file.Close()
				os.Remove(file.Name())
				return "", err
			}
			written += int64(read)
			if total > 0 {
				// Reserve the last 30% for extract and verification.
				i.setStage("下载内核", float64(written)/float64(total)*70, "")
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			os.Remove(file.Name())
			return "", fmt.Errorf("下载中断：%w", readErr)
		}
		if err := ctx.Err(); err != nil {
			file.Close()
			os.Remove(file.Name())
			return "", err
		}
	}
	if err := file.Close(); err != nil {
		os.Remove(file.Name())
		return "", err
	}
	if written == 0 {
		os.Remove(file.Name())
		return "", fmt.Errorf("下载的文件为空")
	}
	return file.Name(), nil
}

// pickAsset chooses the build that matches the platform. amd64 prefers the
// "compatible" build, which runs on every x86-64 CPU.
func pickAsset(assets []asset, target platform) (asset, error) {
	goos, goarch := target.goos, target.goarch
	arch := goarch
	if goarch == "arm" {
		arch = "armv" + defaultString(target.goarm, "7")
	}
	type candidate struct {
		asset asset
		rank  int
	}
	var candidates []candidate
	for _, entry := range assets {
		name := entry.Name
		if !strings.HasPrefix(name, "mihomo-"+goos+"-") {
			continue
		}
		if !strings.HasSuffix(name, ".gz") && !strings.HasSuffix(name, ".zip") {
			continue
		}
		if strings.Contains(name, "go1") {
			continue
		}
		rest := strings.TrimPrefix(name, "mihomo-"+goos+"-")
		if !strings.HasPrefix(rest, arch) {
			continue
		}
		remainder := strings.TrimPrefix(rest, arch)
		if remainder != "" && remainder[0] != '-' && remainder[0] != '.' {
			continue
		}
		rank := 1
		switch {
		case strings.HasPrefix(remainder, "-compatible"):
			rank = 0
		case strings.Contains(remainder, "-v1"), strings.Contains(remainder, "-v2"), strings.Contains(remainder, "-v3"):
			rank = 2
		}
		candidates = append(candidates, candidate{asset: entry, rank: rank})
	}
	if len(candidates) == 0 {
		return asset{}, fmt.Errorf("该平台没有可用的 mihomo 构建：%s/%s", goos, arch)
	}
	sort.SliceStable(candidates, func(a, b int) bool {
		if candidates[a].rank != candidates[b].rank {
			return candidates[a].rank < candidates[b].rank
		}
		return candidates[a].asset.Name < candidates[b].asset.Name
	})
	return candidates[0].asset, nil
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// extractBinary unpacks the downloaded archive into dest and makes it
// executable. Both release formats are supported: .gz for unix and .zip for
// Windows.
func extractBinary(archive, dest string) (string, error) {
	if strings.HasSuffix(archive, ".zip") {
		return extractZip(archive, dest)
	}
	file, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return "", fmt.Errorf("解压失败：%w", err)
	}
	defer reader.Close()
	return writeExecutable(dest, reader)
}

func extractZip(path, dest string) (string, error) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return "", fmt.Errorf("解压失败：%w", err)
	}
	defer reader.Close()
	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(entry.Name), ".exe") {
			continue
		}
		content, err := entry.Open()
		if err != nil {
			return "", err
		}
		defer content.Close()
		return writeExecutable(dest, content)
	}
	return "", fmt.Errorf("压缩包里没有可执行文件")
}

// writeExecutable writes the binary atomically and marks it executable.
func writeExecutable(dest string, content io.Reader) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(filepath.Dir(dest), "mihomo-unpack-*")
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(temp, content); err != nil {
		temp.Close()
		os.Remove(temp.Name())
		return "", err
	}
	if err := temp.Close(); err != nil {
		os.Remove(temp.Name())
		return "", err
	}
	if err := os.Chmod(temp.Name(), 0o755); err != nil {
		os.Remove(temp.Name())
		return "", err
	}
	if err := os.Rename(temp.Name(), dest); err != nil {
		os.Remove(temp.Name())
		return "", err
	}
	return dest, nil
}
