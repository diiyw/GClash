package tunhelper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const LinuxBinary = "/usr/lib/gclash/gclash-tun"

func LinuxUnit(uid int) string   { return "gclash-tun-" + strconv.Itoa(uid) }
func linuxSocket(uid int) string { return "/run/" + LinuxUnit(uid) + ".sock" }

func Installed() bool {
	_, err := os.Stat("/etc/systemd/system/" + LinuxUnit(os.Getuid()) + ".socket")
	return err == nil
}

func Ready() bool {
	info, err := os.Lstat(linuxSocket(os.Getuid()))
	return err == nil && info.Mode()&os.ModeSocket != 0 && Installed()
}

func Install(ctx context.Context) error   { return manage(ctx, "install") }
func Uninstall(ctx context.Context) error { return manage(ctx, "uninstall") }

func manage(ctx context.Context, action string) error {
	if _, err := os.Stat(LinuxBinary); err != nil {
		return errors.New("缺少 TUN 辅助程序，请安装完整的 GClash DEB 包")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("安装 TUN 组件需要 systemd")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/pkexec", LinuxBinary, action)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("系统缺少 pkexec，请先安装 polkit")
		}
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 126 {
			return errors.New("已取消 TUN 组件授权")
		}
		return fmt.Errorf("TUN 组件操作失败：%w %s", err, strings.TrimSpace(string(out)))
	}
	if action == "install" && !Ready() || action == "uninstall" && Installed() {
		return errors.New("TUN 组件状态异常，请检查 systemd 日志")
	}
	return nil
}

func socketPath() string { return linuxSocket(os.Getuid()) }
