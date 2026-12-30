package core

import (
	"errors"
	"fmt"
	"net"
	"strconv"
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
		if server != net.JoinHostPort(s.installed.Host, strconv.Itoa(s.installed.Port)) {
			return nil
		}
		if err := key.SetDWordValue(proxyKey, 0); err != nil {
			return err
		}
		return errors.Join(key.DeleteValue(proxyServerKey), notifyProxyChanged())
	}
	value := net.JoinHostPort(host, strconv.Itoa(port))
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

func (s *sysProxyState) setPAC(address string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, internetSettingsKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err = k.SetStringValue("AutoConfigURL", address); err != nil {
		return err
	}
	if err = k.SetDWordValue(proxyKey, 0); err != nil {
		return err
	}
	return notifyProxyChanged()
}

func (s *sysProxyState) clearPAC(address string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	value, _, err := k.GetStringValue("AutoConfigURL")
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil || value != address {
		return err
	}
	return errors.Join(k.DeleteValue("AutoConfigURL"), notifyProxyChanged())
}

func (s *sysProxyState) matchesProxy() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE)
	if err != nil {
		return false, err
	}
	defer k.Close()
	if s.installed.AutoConfig != "" {
		value, _, err := k.GetStringValue("AutoConfigURL")
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return value == s.installed.AutoConfig, err
	}
	enabled, _, _ := k.GetIntegerValue(proxyKey)
	server, _, _ := k.GetStringValue(proxyServerKey)
	return enabled == 1 && server == net.JoinHostPort(s.installed.Host, strconv.Itoa(s.installed.Port)), nil
}
