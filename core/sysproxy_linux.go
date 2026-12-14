package core

import (
	"fmt"
	"os/exec"
	"strings"
)

// setSystemProxy writes the desktop proxy configuration through GSettings.
func (*sysProxyState) setSystemProxy(host string, port int, enable bool, bypass []string) error {
	if !enable {
		return clearGNOMEProxy()
	}
	for _, schema := range []string{"org.gnome.system.proxy.http", "org.gnome.system.proxy.https"} {
		if err := runGSettings("set", schema, "host", host); err != nil {
			return err
		}
		if err := runGSettings("set", schema, "port", fmt.Sprint(port)); err != nil {
			return err
		}
	}
	if err := runGSettings("set", "org.gnome.system.proxy.socks", "host", host); err != nil {
		return err
	}
	if err := runGSettings("set", "org.gnome.system.proxy.socks", "port", fmt.Sprint(port)); err != nil {
		return err
	}
	quoted := make([]string, len(bypass))
	for index, item := range bypass {
		item = strings.ReplaceAll(item, "\\", "\\\\")
		quoted[index] = "'" + strings.ReplaceAll(item, "'", "\\'") + "'"
	}
	if err := runGSettings("set", "org.gnome.system.proxy", "ignore-hosts", "["+strings.Join(quoted, ", ")+"]"); err != nil {
		return err
	}
	return runGSettings("set", "org.gnome.system.proxy", "mode", "manual")
}

func clearGNOMEProxy() error {
	if _, err := exec.LookPath("gsettings"); err != nil {
		// Without gsettings there is nothing we installed to undo.
		return nil
	}
	return runGSettings("set", "org.gnome.system.proxy", "mode", "none")
}

func runGSettings(args ...string) error {
	binary, err := exec.LookPath("gsettings")
	if err != nil {
		return fmt.Errorf("gclash: system proxy needs gsettings: %w", err)
	}
	command := exec.Command(binary, args...)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("gclash: gsettings %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}
