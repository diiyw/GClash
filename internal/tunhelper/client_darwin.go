package tunhelper

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func Installed() bool {
	j := userJob(os.Getuid())
	for _, path := range []string{j.binary, j.plist} {
		if _, err := os.Lstat(path); err == nil {
			return true
		}
	}
	return false
}

func Ready() bool {
	j := userJob(os.Getuid())
	info, err := os.Lstat(j.socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	for _, path := range []string{j.binary, j.plist} {
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func Install(ctx context.Context) error {
	if Ready() {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	if filepath.Ext(bundle) != ".app" {
		return errors.New("安装 TUN 组件需要使用完整的 GClash.app 安装包")
	}
	source := filepath.Join(bundle, "Contents", "Helpers", "gclash-tun")
	data, err := os.ReadFile(source)
	if err != nil {
		return fmt.Errorf("找不到 TUN 组件，请使用完整的 GClash.app 安装包：%w", err)
	}
	// Check the helper as nested code in this bundle. The privileged copy
	// is also checked against the digest of these bytes after authorization.
	if err := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", bundle).Run(); err != nil {
		return fmt.Errorf("GClash 安装包签名校验失败，请重新安装：%w", err)
	}
	if err := authorize(ctx, "GClash 需要安装 TUN 组件，以便按需创建虚拟网卡。", userJob(os.Getuid()).installScript(source, sha256.Sum256(data))); err != nil {
		return err
	}
	if !Ready() {
		return errors.New("TUN 组件未就绪，请检查「系统设置 → 通用 → 登录项与扩展」中的后台项目")
	}
	return nil
}

func Uninstall(ctx context.Context) error {
	if !Installed() {
		return nil
	}
	if err := authorize(ctx, "GClash 将关闭 TUN 并卸载当前账户的 TUN 组件。", userJob(os.Getuid()).removeScript()); err != nil {
		return err
	}
	if Installed() {
		return errors.New("未能完全卸载 TUN 组件")
	}
	return nil
}

const appleScript = `on run argv
do shell script (item 1 of argv) with prompt (item 2 of argv) with administrator privileges
end run`

func authorize(ctx context.Context, prompt, script string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", appleScript, script, prompt)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if strings.Contains(string(out), "(-128)") {
		return errors.New("已取消 TUN 组件授权")
	}
	return fmt.Errorf("TUN 组件操作失败：%w %s", err, strings.TrimSpace(string(out)))
}

func socketPath() string { return userJob(os.Getuid()).socket }
