//go:build !windows

// Package autostart manages GClash's per-user login item. The OS entry is the
// source of truth, so restoring a settings backup never registers an app.
package autostart

import (
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func entryPath() (string, error) {
	switch runtime.GOOS {
	case "linux":
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "autostart", "gclash.desktop"), nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, "Library", "LaunchAgents", "com.gclash.desktop.plist"), nil
	default:
		return "", errors.New("当前系统不支持开机启动")
	}
}

func desktopEntry(exe string) (string, error) {
	if strings.ContainsAny(exe, "=\n\r") {
		return "", errors.New("程序路径包含开机启动不支持的字符")
	}
	// Desktop entries unescape the string value before parsing Exec quotes.
	quoted := strings.NewReplacer("\\", "\\\\", `"`, `\"`, "$", `\$`, "`", "\\`", "%", "%%").Replace(exe)
	quoted = strings.ReplaceAll(quoted, `\`, `\\`)
	return "[Desktop Entry]\nType=Application\nName=GClash\nExec=\"" + quoted + "\"\nIcon=gclash\nTerminal=false\n", nil
}

func launchAgent(exe string) string {
	var path strings.Builder
	xml.EscapeText(&path, []byte(exe))
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.gclash.desktop</string>
  <key>ProgramArguments</key><array><string>` + path.String() + `</string></array>
  <key>RunAtLoad</key><true/>
</dict>
</plist>
`
}

func Enabled() (bool, error) {
	path, err := entryPath()
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if runtime.GOOS == "linux" {
		for line := range strings.SplitSeq(string(data), "\n") {
			switch strings.TrimSpace(line) {
			case "Hidden=true", "X-GNOME-Autostart-enabled=false":
				return false, nil
			}
		}
	}
	return len(data) > 0, nil
}

func SetEnabled(enabled bool) error {
	path, err := entryPath()
	if err != nil {
		return err
	}
	if !enabled {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var data string
	if runtime.GOOS == "darwin" {
		data = launchAgent(exe)
	} else {
		data, err = desktopEntry(exe)
		if err != nil {
			return err
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".gclash-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
