package core

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

const proxySchema = "org.gnome.system.proxy"

var proxySchemas = []string{proxySchema + ".http", proxySchema + ".https", proxySchema + ".socks"}

// setSystemProxy writes the desktop proxy configuration through GSettings.
func (s *sysProxyState) setSystemProxy(host string, port int, enable bool, bypass []string) error {
	if !enable {
		return s.clearGNOMEProxy()
	}
	for _, schema := range proxySchemas {
		if err := runGSettings("set", schema, "host", host); err != nil {
			return err
		}
		if err := runGSettings("set", schema, "port", strconv.Itoa(port)); err != nil {
			return err
		}
	}
	quoted := make([]string, len(bypass))
	for index, item := range bypass {
		item = strings.ReplaceAll(item, "\\", "\\\\")
		quoted[index] = "'" + strings.ReplaceAll(item, "'", "\\'") + "'"
	}
	if err := runGSettings("set", proxySchema, "ignore-hosts", "["+strings.Join(quoted, ", ")+"]"); err != nil {
		return err
	}
	return setGNOMEProxyMode("manual")
}

func (s *sysProxyState) clearGNOMEProxy() error {
	// The user may have replaced a proxy in system settings since our last
	// write. Only reset endpoints that still belong to this session.
	var owned []string
	otherProxy := false
	for _, schema := range proxySchemas {
		host, err := getGSettings(schema, "host")
		if err != nil {
			return err
		}
		if host == "" {
			continue
		}
		port, err := getGSettings(schema, "port")
		if err != nil {
			return err
		}
		if host == s.installed.Host && port == strconv.Itoa(s.installed.Port) {
			owned = append(owned, schema)
		} else {
			otherProxy = true
		}
	}
	if len(owned) > 0 && !otherProxy {
		mode, err := getGSettings(proxySchema, "mode")
		if err != nil {
			return err
		}
		if mode == "manual" {
			if err := setGNOMEProxyMode("none"); err != nil {
				return err
			}
		}
	}
	var clearErr error
	for _, schema := range owned {
		clearErr = errors.Join(clearErr, runGSettings("reset", schema, "host"), runGSettings("reset", schema, "port"))
	}
	return clearErr
}

// A failed dconf commit can leave gsettings with a successful exit status.
func setGNOMEProxyMode(mode string) error {
	if err := runGSettings("set", proxySchema, "mode", mode); err != nil {
		return err
	}
	got, err := getGSettings(proxySchema, "mode")
	if err != nil {
		return err
	}
	if got != mode {
		return fmt.Errorf("系统代理模式仍为 %s，未能切换到 %s", got, mode)
	}
	return nil
}

func getGSettings(schema, key string) (string, error) {
	output, err := exec.Command("gsettings", "get", schema, key).Output()
	if err != nil {
		return "", fmt.Errorf("gclash: gsettings get %s %s: %w", schema, key, err)
	}
	return strings.Trim(strings.TrimSpace(string(output)), "'"), nil
}

func runGSettings(args ...string) error {
	command := exec.Command("gsettings", args...)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("gclash: gsettings %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}
