package core

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

// Release builds replace the contents with the exact Git tag before packaging.
//
//go:embed app-version.txt
var appBuildTag string

func AppVersion() string {
	if tag := strings.TrimSpace(appBuildTag); semver.IsValid(tag) {
		return tag
	}
	if info, ok := debug.ReadBuildInfo(); ok && semver.IsValid(info.Main.Version) {
		return info.Main.Version
	}
	return "dev"
}

const appReleaseAPI = "https://api.github.com/repos/diiyw/GClash/releases/latest"

type AppRelease struct {
	Version string
	asset   asset
}

func CheckAppUpdate(ctx context.Context) (*AppRelease, error) {
	return checkAppUpdate(ctx, nil, appReleaseAPI)
}

// CheckAppUpdate retries a failed version check through the running core.
func (e *Engine) CheckAppUpdate(ctx context.Context) (*AppRelease, error) {
	return checkAppUpdate(ctx, e, appReleaseAPI)
}

func checkAppUpdate(ctx context.Context, e *Engine, apiURL string) (*AppRelease, error) {
	var doc release
	err := e.withProxyRetry(ctx, http.DefaultClient, "检查 GClash 更新", func(client *http.Client) error {
		attempt, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var err error
		doc, err = fetchRelease(attempt, client, apiURL, "GClash")
		return err
	})
	if err != nil {
		return nil, err
	}
	return selectAppRelease(doc, AppVersion(), runtime.GOOS, runtime.GOARCH)
}

// Verify checks the staged file again in case it changed while the user was
// deciding whether to install.
func (r *AppRelease) Verify(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != r.asset.Size {
		return fmt.Errorf("安装包不完整，请重新下载")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if !strings.EqualFold(r.asset.Digest, fmt.Sprintf("sha256:%x", hash.Sum(nil))) {
		return fmt.Errorf("安装包校验失败，请重新下载")
	}
	return nil
}

func selectAppRelease(doc release, current, system, arch string) (*AppRelease, error) {
	if !semver.IsValid(doc.Tag) {
		return nil, fmt.Errorf("无法识别 GClash 发布版本 %q", doc.Tag)
	}
	if doc.Draft || doc.Prerelease || semver.Prerelease(doc.Tag) != "" || semver.Compare(doc.Tag, current) <= 0 {
		return nil, nil
	}
	var suffix string
	switch {
	case system == "linux" && arch == "amd64":
		suffix = "amd64.deb"
	case system == "windows" && arch == "amd64":
		suffix = "x64.msi"
	case system == "darwin" && (arch == "amd64" || arch == "arm64"):
		suffix = arch + ".pkg"
	default:
		return nil, fmt.Errorf("尚无适用于 %s/%s 的 GClash 安装包", system, arch)
	}
	name := "GClash_" + strings.TrimPrefix(doc.Tag, "v") + "_" + suffix
	for _, a := range doc.Assets {
		if a.Name != name {
			continue
		}
		hash, err := hex.DecodeString(strings.TrimPrefix(a.Digest, "sha256:"))
		if !strings.HasPrefix(a.Digest, "sha256:") || err != nil || len(hash) != sha256.Size || a.Size <= 0 {
			return nil, fmt.Errorf("发布页缺少 %s 的大小或 SHA-256 校验值", name)
		}
		return &AppRelease{Version: doc.Tag, asset: a}, nil
	}
	return nil, fmt.Errorf("发布页缺少安装包 %s", name)
}

// Download writes a private temporary file. Only a complete, verified installer
// gets its final extension, which the desktop installer uses to open it.
func (r *AppRelease) Download(ctx context.Context, dir string, progress func(int)) (string, error) {
	return r.download(ctx, http.DefaultClient, dir, progress)
}

// DownloadAppUpdate starts a fresh, independently verified download on retry.
func (e *Engine) DownloadAppUpdate(ctx context.Context, r *AppRelease, dir string, progress func(int)) (string, error) {
	var path string
	retrying := false
	err := e.withProxyRetry(ctx, http.DefaultClient, "下载 GClash 更新", func(client *http.Client) error {
		if retrying {
			progress(0)
		}
		retrying = true
		var err error
		path, err = r.download(ctx, client, dir, progress)
		return err
	})
	return path, err
}

func (r *AppRelease) download(ctx context.Context, client *http.Client, dir string, progress func(int)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.asset.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载安装包失败：HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	writer := io.MultiWriter(file, hash)
	reader := io.LimitReader(resp.Body, r.asset.Size+1)
	buf := make([]byte, 128<<10)
	var written int64
	lastPercent := -1
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if _, err := writer.Write(buf[:n]); err != nil {
				file.Close()
				return "", err
			}
			written += int64(n)
			percent := min(99, int(100*written/r.asset.Size))
			if percent != lastPercent {
				lastPercent = percent
				progress(percent)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			return "", readErr
		}
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if written != r.asset.Size || !strings.EqualFold(r.asset.Digest, fmt.Sprintf("sha256:%x", hash.Sum(nil))) {
		return "", fmt.Errorf("安装包校验失败，请重新下载")
	}
	dest := filepath.Join(dir, r.asset.Name)
	if err := os.Rename(file.Name(), dest); err != nil {
		return "", err
	}
	progress(100)
	return dest, nil
}
