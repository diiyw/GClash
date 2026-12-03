package core

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
)

// OpenAppInstaller hands the verified file to a process that survives window
// teardown. The normal Onix close path can then stop mihomo and reset the proxy.
func OpenAppInstaller(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		system := filepath.Join(os.Getenv("SystemRoot"), "System32")
		ps := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
		// Wait for Windows to release the running executable before MSI replaces it.
		cmd = exec.Command(ps, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command",
			"Wait-Process -Id $env:GCLASH_EXIT_PID -ErrorAction SilentlyContinue; & $env:SystemRoot\\System32\\msiexec.exe /i $env:GCLASH_INSTALLER")
		cmd.Env = append(os.Environ(), "GCLASH_INSTALLER="+path, "GCLASH_EXIT_PID="+strconv.Itoa(os.Getpid()))
	case "darwin":
		// open returns once Installer.app accepts the package.
		return exec.Command("/usr/bin/open", "-a", "Installer", path).Run()
	case "linux":
		pkexec, err := exec.LookPath("pkexec")
		if err != nil {
			return fmt.Errorf("系统缺少 pkexec，无法打开 DEB 安装程序")
		}
		const installDeb = `
while kill -0 "$1" 2>/dev/null; do sleep 0.2; done
if "$2" /usr/bin/dpkg --install "$3"; then
    exec /usr/lib/gclash/GClash
fi
if command -v zenity >/dev/null; then
    zenity --error --text="GClash 安装未完成。可重新打开程序后重试。"
elif command -v notify-send >/dev/null; then
    notify-send GClash "安装未完成。可重新打开程序后重试。"
fi`
		cmd = exec.Command("/bin/sh", "-c", installDeb, "gclash-update", strconv.Itoa(os.Getpid()), pkexec, path)
	default:
		return fmt.Errorf("不支持此平台的安装包")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
