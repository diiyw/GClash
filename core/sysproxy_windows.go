package core

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsKey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	proxyKey            = "ProxyEnable"
	proxyServerKey      = "ProxyServer"
	proxyOverrideKey    = "ProxyOverride"
)

var wininet = windows.NewLazySystemDLL("wininet.dll")

// setSystemProxy writes the WinINet proxy settings used by most browsers.
func (s *sysProxyState) setSystemProxy(host string, port int, enable bool, bypass []string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, internetSettingsKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("gclash: open internet settings: %w", err)
	}
	defer key.Close()
	if !enable {
		server, _, err := key.GetStringValue(proxyServerKey)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if server != fmt.Sprintf("%s:%d", s.installed.Host, s.installed.Port) {
			return nil
		}
		if err := key.SetDWordValue(proxyKey, 0); err != nil {
			return err
		}
		return errors.Join(key.DeleteValue(proxyServerKey), notifyProxyChanged())
	}
	value := fmt.Sprintf("%s:%d", host, port)
	if err := key.SetStringValue(proxyServerKey, value); err != nil {
		return err
	}
	if err := key.SetStringValue(proxyOverrideKey, strings.Join(bypass, ";")); err != nil {
		return err
	}
	if err := key.SetDWordValue(proxyKey, 1); err != nil {
		return err
	}
	return notifyProxyChanged()
}

// notifyProxyChanged tells WinINet that the settings changed.
func notifyProxyChanged() error {
	proc := wininet.NewProc("InternetSetOptionW")
	if err := proc.Find(); err != nil {
		return nil
	}
	const (
		optionSettingsChanged = 39
		optionRefresh         = 37
	)
	proc.Call(0, optionSettingsChanged, 0, 0)
	proc.Call(0, optionRefresh, 0, 0)
	return nil
}
