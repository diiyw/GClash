package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// sysProxyState persists the system proxy that GClash installed so a crash
// cannot leave the desktop pointing at a dead port.
type sysProxyState struct {
	mu      sync.Mutex
	path    string
	current bool
	// installed tracks cleanup across restarts, including the macOS services
	// that may no longer be the primary route. Accessed under the engine lifecycle lock.
	installed sysProxyRecord
	pac       *pacServer
}

type sysProxyRecord struct {
	Enabled     bool     `json:"enabled"`
	Host        string   `json:"host"`
	Port        int      `json:"port"`
	Bypass      string   `json:"bypass"`
	Platform    string   `json:"platform"`
	AutoConfig  string   `json:"autoConfig,omitempty"`
	MacServices []string `json:"macServices,omitempty"`
}

func newSysProxyState(storePath string) *sysProxyState {
	return &sysProxyState{path: filepath.Join(filepath.Dir(storePath), "system-proxy.json")}
}

// load recovers the previous session's cleanup record, independently of the
// user's preference to enable the proxy once the next core is ready.
func (s *sysProxyState) load() {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var record sysProxyRecord
	if json.Unmarshal(data, &record) != nil || !record.Enabled ||
		(record.Platform != "" && record.Platform != runtime.GOOS) {
		return
	}
	s.installed = record
}

// clearSystemProxy releases the desktop proxy without changing the saved
// switch. A failed OS operation keeps the record for the next cleanup attempt.
func (e *Engine) clearSystemProxy() error {
	err := e.applySystemProxy(Settings{})
	if err != nil {
		e.Log("error", "清除系统代理失败：%v", err)
	}
	return err
}

// mark records the switch without touching the operating system, which is what
// a core-less session (tests) needs.
func (s *sysProxyState) mark(enabled bool) {
	s.mu.Lock()
	s.current = enabled
	s.mu.Unlock()
}

func (s *sysProxyState) enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (e *Engine) applySystemProxy(settings Settings) error {
	if !e.Enabled {
		e.proxy.mark(settings.SystemProxy)
		return nil
	}
	if !settings.SystemProxy && !e.proxy.enabled() && !e.proxy.installed.Enabled && len(e.proxy.installed.MacServices) == 0 {
		return nil
	}
	s := e.proxy
	if s.installed.AutoConfig != "" && (!settings.SystemProxy || !settings.Network.PAC) {
		if err := s.clearPAC(s.installed.AutoConfig); err != nil {
			return err
		}
		s.stopPAC()
		s.installed.AutoConfig = ""
		if err := s.record(false, "", 0, ""); err != nil {
			return err
		}
		if !settings.SystemProxy {
			return nil
		}
	}
	if settings.SystemProxy && settings.Network.PAC {
		if s.installed.Enabled && s.installed.AutoConfig == "" {
			if err := s.setSystemProxy("", 0, false, nil); err != nil {
				return err
			}
			if err := s.record(false, "", 0, ""); err != nil {
				return err
			}
		}
		return s.enablePAC(settings)
	}
	host, port := "", 0
	var entries []string
	if settings.SystemProxy {
		host, port = settings.Network.Host, settings.MixedPort
		if host == "" {
			host = "127.0.0.1"
		}
		entries = systemProxyBypassForOS(runtime.GOOS, settings.ProxyBypassEntries())
	}
	if err := e.proxy.setSystemProxy(host, port, settings.SystemProxy, entries); err != nil {
		// Enabling may have updated some settings before the OS reported an error.
		if settings.SystemProxy && (runtime.GOOS == "darwin" || !e.proxy.enabled()) {
			// Ownership checks also apply to a partially installed endpoint.
			if !e.proxy.installed.Enabled {
				e.proxy.installed.Host, e.proxy.installed.Port = host, port
			}
			clearErr := e.proxy.setSystemProxy("", 0, false, nil)
			if runtime.GOOS == "darwin" {
				e.proxy.mark(false)
				if clearErr == nil && e.proxy.installed.Enabled {
					clearErr = e.proxy.record(false, "", 0, "")
				}
			}
			err = errors.Join(err, clearErr)
		}
		return err
	}
	return e.proxy.record(settings.SystemProxy, host, port, strings.Join(entries, ", "))
}

// ProxyBypassEntries loads one editable list. A nil list marks older settings
// whose stored addresses were always appended to the defaults.
func (s Settings) ProxyBypassEntries() []string {
	if s.SystemProxyBypassList != nil {
		return slices.Clone(s.SystemProxyBypassList)
	}
	entries := []string{"127.0.0.0/8", "::1", "192.168.0.0/16", "10.0.0.0/8",
		"172.16.0.0/12", "169.254.0.0/16", "localhost", "*.localhost", "*.local"}
	for _, entry := range splitProxyBypass(s.SystemProxyBypass) {
		if !slices.Contains(entries, entry) {
			entries = append(entries, entry)
		}
	}
	return entries
}

func systemProxyBypassForOS(goos string, entries []string) []string {
	if goos != "windows" {
		return entries
	}
	patterns := make([]string, 0, len(entries))
	for _, entry := range entries {
		switch entry {
		case "127.0.0.0/8":
			entry = "127.*"
		case "::1":
			entry = "[::1]"
		case "10.0.0.0/8":
			entry = "10.*"
		case "192.168.0.0/16":
			entry = "192.168.*"
		case "169.254.0.0/16":
			entry = "169.254.*"
		case "172.16.0.0/12":
			for secondOctet := 16; secondOctet <= 31; secondOctet++ {
				patterns = append(patterns, fmt.Sprintf("172.%d.*", secondOctet))
			}
			continue
		}
		patterns = append(patterns, entry)
	}
	return patterns
}

func (s *sysProxyState) record(enabled bool, host string, port int, bypass string) error {
	s.mark(enabled)
	record := sysProxyRecord{Enabled: enabled, Host: host, Port: port, Bypass: bypass, Platform: runtime.GOOS, AutoConfig: s.installed.AutoConfig, MacServices: s.installed.MacServices}
	s.installed = record
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, data, 0o600)
}

func splitProxyBypass(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || unicode.IsSpace(r)
	})
}

// ParseSystemProxyBypass reads pasted bypass patterns in the system proxy form.
func ParseSystemProxyBypass(value string) ([]string, error) {
	entries := splitProxyBypass(value)
	for _, entry := range entries {
		if strings.HasPrefix(entry, "-") || strings.ContainsAny(entry, "'\"\\\x00") {
			return nil, fmt.Errorf("请输入有效的代理绕过地址（%s）", entry)
		}
	}
	return entries, nil
}

// SetSystemProxy toggles the operating system proxy.
func (e *Engine) SetSystemProxy(enabled bool) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	defer e.routingRevision.Add(1)
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	if enabled && e.Enabled && !e.ProcessAlive() {
		return errors.New("内核未运行，无法开启系统代理")
	}
	settings := e.store.SettingsSnapshot()
	previousChoice := settings.SystemProxy
	previous := settings
	previous.SystemProxy = e.proxy.enabled()
	settings.SystemProxy = enabled
	if err := e.applySystemProxy(settings); err != nil {
		return errors.Join(err, e.applySystemProxy(previous))
	}
	save := func(enabled bool) error {
		return e.store.Update(func(state *State) error {
			state.Settings.SystemProxy = enabled
			return nil
		})
	}
	if err := save(enabled); err != nil {
		return errors.Join(err, save(previousChoice), e.applySystemProxy(previous))
	}
	if !enabled && !settings.DisableAutoClose && e.Enabled && e.ProcessAlive() {
		e.closeAllAfterSwitch(e.Client())
	}
	e.Log("info", "系统代理：%s", onOffText(enabled))
	return nil
}

// SetSystemProxyOptions updates the mixed listener and the desktop bypass list.
func (e *Engine) SetSystemProxyOptions(port int, allowLan bool, bypass string) error {
	if port < 1 || port > 65535 {
		return errors.New("混合端口应为 1 到 65535 之间的整数")
	}
	entries, err := ParseSystemProxyBypass(bypass)
	if err != nil {
		return err
	}
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	previous := e.store.SettingsSnapshot()
	settings := previous
	settings.MixedPort = port
	if err := settings.writeNetwork(&strings.Builder{}, nil); err != nil {
		return err
	}
	settings.AllowLan = allowLan
	settings.SystemProxyBypass = ""
	settings.SystemProxyBypassList = append([]string{}, entries...)
	client := e.Client()
	live := e.Enabled && client != nil && e.ProcessAlive()
	changeListener := live && (port != previous.MixedPort || allowLan != previous.AllowLan)
	changeProxy := live && settings.SystemProxy && (port != previous.MixedPort || !slices.Equal(entries, previous.ProxyBypassEntries()))
	save := func(values Settings) error {
		return e.store.Update(func(state *State) error {
			state.Settings.MixedPort = values.MixedPort
			state.Settings.AllowLan = values.AllowLan
			state.Settings.SystemProxyBypass = values.SystemProxyBypass
			state.Settings.SystemProxyBypassList = values.SystemProxyBypassList
			return nil
		})
	}
	if changeListener {
		if err := e.patchMixedListener(client, settings); err != nil {
			return errors.Join(err, e.patchMixedListener(client, previous))
		}
	}
	if changeProxy {
		err = e.applySystemProxy(settings)
	}
	if err == nil {
		err = save(settings)
		if err == nil {
			_, err = e.writeConfig()
		}
		if err != nil {
			err = errors.Join(err, save(previous))
		}
	}
	if err != nil {
		if changeListener {
			err = errors.Join(err, e.patchMixedListener(client, previous))
		}
		if changeProxy {
			err = errors.Join(err, e.applySystemProxy(previous))
		}
		return err
	}
	if changeListener {
		e.mu.Lock()
		e.appliedPort = port
		e.mu.Unlock()
	}
	e.Log("info", "已保存系统代理设置（混合端口 %d）", port)
	return nil
}

func (e *Engine) patchMixedListener(client *Client, settings Settings) error {
	ctx, cancel := context.WithTimeout(e.lifecycle, 10*time.Second)
	defer cancel()
	if err := client.PatchConfigs(ctx, map[string]any{"mixed-port": settings.MixedPort, "allow-lan": settings.AllowLan}); err != nil {
		return err
	}
	config, err := client.Configs(ctx)
	if err != nil {
		return err
	}
	if config.MixedPort != settings.MixedPort || config.AllowLan != settings.AllowLan {
		return fmt.Errorf("内核未能应用混合端口 %d，请检查端口占用和内核日志", settings.MixedPort)
	}
	return nil
}
