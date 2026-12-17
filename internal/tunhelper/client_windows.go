package tunhelper

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
)

func ServiceName(sid string) string { return "GClashTun-" + sid }
func PipeName(sid string) string    { return `\\.\pipe\` + ServiceName(sid) }

func WindowsBinary() (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "GClash", "gclash-tun.exe"), nil
}

func currentSID() string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ""
	}
	return user.User.Sid.String()
}

func Installed() bool {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+ServiceName(currentSID()), registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	key.Close()
	return true
}

func Ready() bool {
	mgr, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(mgr)
	name, err := windows.UTF16PtrFromString(ServiceName(currentSID()))
	if err != nil {
		return false
	}
	handle, err := windows.OpenService(mgr, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(handle)
	var status windows.SERVICE_STATUS
	return windows.QueryServiceStatus(handle, &status) == nil && status.CurrentState == uint32(svc.Running)
}

func Install(ctx context.Context) error   { return manage(ctx, "install") }
func Uninstall(ctx context.Context) error { return manage(ctx, "uninstall") }

func manage(ctx context.Context, action string) error {
	path, err := WindowsBinary()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return errors.New("缺少 TUN 服务，请使用完整的 GClash MSI 安装包")
	}
	sid := currentSID()
	if sid == "" {
		return errors.New("无法确定当前 Windows 账户")
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	// Pass only the fixed operation and SID. Never elevate the GUI, a core
	// from the settings page, or code from a user-writable directory.
	const ps = `$ErrorActionPreference='Stop'
try {
 $p=Start-Process -FilePath $env:GCLASH_HELPER -ArgumentList $env:GCLASH_ACTION,$env:GCLASH_SID -Verb RunAs -PassThru -Wait
 exit $p.ExitCode
} catch { exit 1223 }`
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", ps)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(os.Environ(), "GCLASH_HELPER="+path, "GCLASH_ACTION="+action, "GCLASH_SID="+sid)
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1223 {
			return errors.New("已取消 TUN 组件授权或系统拒绝了提权")
		}
		return fmt.Errorf("TUN 服务操作失败：%w", err)
	}
	for range 50 {
		if action == "install" && Ready() || action == "uninstall" && !Installed() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return errors.New("TUN 服务状态异常，请检查 Windows 服务")
}

func Open(ctx context.Context, r Request) (*os.File, net.Conn, error) {
	if err := r.Validate(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	pipe, err := winio.DialPipeContext(ctx, PipeName(currentSID()))
	if err != nil {
		return nil, nil, fmt.Errorf("无法连接 TUN 服务：%w", err)
	}
	return ConnectBridge(ctx, pipe, r)
}
