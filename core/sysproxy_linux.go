package core

import (
	"fmt"
	"os/exec"
	"strings"
)

// setSystemProxy writes the desktop proxy configuration. Linux delegates to
// the GNOME/KDE settings daemons that most distributions ship.
func setSystemProxy(host string, port int, enable bool, bypass string) error {
	if !enable {
		return clearGNOMEProxy()
	}
	url := fmt.Sprintf("http://%s:%d", host, port)
	if err := runGSettings("set", "org.gnome.system.proxy", "mode", "manual"); err != nil {
		return err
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
	ignore := []string{"localhost", "127.0.0.0/8", "::1", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}
	if bypass != "" {
		ignore = append(ignore, strings.Split(bypass, ",")...)
	}
	quoted := make([]string, len(ignore))
	for index, item := range ignore {
		quoted[index] = "'" + item + "'"
	}
	if err := runGSettings("set", "org.gnome.system.proxy", "ignore-hosts", "["+strings.Join(quoted, ", ")+"]"); err != nil {
		return err
	}
	_ = url
	return nil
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
