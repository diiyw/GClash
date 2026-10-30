package core

import (
	"fmt"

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
func setSystemProxy(host string, port int, enable bool, bypass string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, internetSettingsKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("gclash: open internet settings: %w", err)
	}
	defer key.Close()
	if !enable {
		if err := key.SetDWordValue(proxyKey, 0); err != nil {
			return err
		}
		return notifyProxyChanged()
	}
	value := fmt.Sprintf("%s:%d", host, port)
	if err := key.SetDWordValue(proxyKey, 1); err != nil {
		return err
	}
	if err := key.SetStringValue(proxyServerKey, value); err != nil {
		return err
	}
	if bypass == "" {
		bypass = "localhost;127.*;10.*;172.16.*;192.168.*"
	}
	if err := key.SetStringValue(proxyOverrideKey, bypass); err != nil {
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
	if _, _, callErr := proc.Call(0, optionSettingsChanged, 0, 0); callErr != nil && callErr != windows.ERROR_SUCCESS {
		return nil
	}
	proc.Call(0, optionRefresh, 0, 0)
	return nil
}
