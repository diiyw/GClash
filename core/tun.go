package core

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type TunOptions struct {
	Device              string   `json:"device" yaml:"device"`
	MTU                 uint32   `json:"mtu" yaml:"mtu,omitempty"`
	DNSMode             string   `json:"dns-mode" yaml:"dns-mode,omitempty"`
	DNSHijack           []string `json:"dns-hijack" yaml:"dns-hijack"`
	AutoRoute           bool     `json:"auto-route" yaml:"auto-route"`
	AutoDetectInterface bool     `json:"auto-detect-interface" yaml:"auto-detect-interface"`
	StrictRoute         bool     `json:"strict-route" yaml:"strict-route,omitempty"`
	AutoRedirect        bool     `json:"auto-redirect" yaml:"auto-redirect,omitempty"`
	RouteAddress        []string `json:"route-address" yaml:"route-address,omitempty"`
	RouteExcludeAddress []string `json:"route-exclude-address" yaml:"route-exclude-address,omitempty"`
}

// EffectiveTunOptions keeps the previous routing and DNS defaults for old stores.
func (s Settings) EffectiveTunOptions() TunOptions {
	if s.TunOptions == nil {
		options := TunOptions{AutoRoute: true, AutoDetectInterface: true, DNSHijack: []string{"any:53"}}
		if runtime.GOOS != "darwin" {
			options.Device = "gclash-tun"
		}
		return options
	}
	options := *s.TunOptions
	options.DNSHijack = slices.Clone(options.DNSHijack)
	options.RouteAddress = slices.Clone(options.RouteAddress)
	options.RouteExcludeAddress = slices.Clone(options.RouteExcludeAddress)
	return options
}

type tunConfig struct {
	Enable     bool   `json:"enable" yaml:"enable"`
	Stack      string `json:"stack" yaml:"stack"`
	TunOptions `yaml:",inline"`
}

func (s Settings) tunConfig() tunConfig {
	options := s.EffectiveTunOptions()
	// PATCH uses nil to mean "keep the old value". Send empty arrays to reset
	// previously configured lists, and mask the Linux-only redirect on other OSes.
	options.DNSHijack = append([]string{}, options.DNSHijack...)
	options.RouteAddress = append([]string{}, options.RouteAddress...)
	options.RouteExcludeAddress = append([]string{}, options.RouteExcludeAddress...)
	options.AutoRedirect = options.AutoRedirect && options.AutoRoute && runtime.GOOS == "linux"
	return tunConfig{Enable: s.Tun, Stack: s.TunStackOrDefault(), TunOptions: options}
}

func (o TunOptions) validate() error {
	if strings.ContainsAny(o.Device, " \t\r\n\x00/") {
		return errors.New("请输入有效的 TUN 网卡名称")
	}
	if runtime.GOOS == "darwin" && o.Device != "" {
		number, found := strings.CutPrefix(o.Device, "utun")
		if _, err := strconv.ParseUint(number, 10, 31); !found || err != nil {
			return errors.New("macOS 的 TUN 网卡名称应为 utun 加数字，或留空自动分配")
		}
	}
	switch o.DNSMode {
	case "", "disabled", "native", "hijack":
	default:
		return errors.New("请选择有效的系统 DNS 模式")
	}
	if o.AutoRedirect && runtime.GOOS == "linux" && !o.AutoRoute {
		return errors.New("自动重定向需要启用自动路由")
	}
	for _, entry := range o.DNSHijack {
		target := entry
		if protocol, address, ok := strings.Cut(entry, "://"); ok {
			if protocol != "tcp" && protocol != "udp" {
				return fmt.Errorf("DNS 劫持协议应为 TCP 或 UDP（%s）", entry)
			}
			target = address
		}
		target = strings.Replace(target, "any:", "0.0.0.0:", 1)
		if addr, err := netip.ParseAddrPort(target); err != nil || addr.Port() == 0 {
			return fmt.Errorf("请输入带端口的 DNS 劫持地址（%s）", entry)
		}
	}
	for _, entries := range [][]string{o.RouteAddress, o.RouteExcludeAddress} {
		for _, entry := range entries {
			if _, err := netip.ParsePrefix(entry); err != nil {
				return fmt.Errorf("请输入有效的路由网段 CIDR（%s）", entry)
			}
		}
	}
	return nil
}

// SetTunOptions saves the desktop TUN options and applies them to an active TUN.
// A nil options argument changes just the stack from the overview shortcut.
func (e *Engine) SetTunOptions(stack string, options *TunOptions) error {
	return e.updateTun(false, func(settings *Settings) error {
		settings.TunStack = stack
		if settings.TunStackOrDefault() != stack {
			return errors.New("请选择有效的 TUN 协议栈")
		}
		if options != nil {
			copyOptions := *options
			copyOptions.DNSHijack = slices.Clone(options.DNSHijack)
			copyOptions.RouteAddress = slices.Clone(options.RouteAddress)
			copyOptions.RouteExcludeAddress = slices.Clone(options.RouteExcludeAddress)
			settings.TunOptions = &copyOptions
		}
		return settings.EffectiveTunOptions().validate()
	})
}

// SetTun changes the live TUN state and checks that mihomo created the device.
func (e *Engine) SetTun(enabled bool) error {
	return e.updateTun(enabled, func(settings *Settings) error {
		settings.Tun = enabled
		if enabled {
			return settings.EffectiveTunOptions().validate()
		}
		return nil
	})
}

func (e *Engine) updateTun(needsCore bool, update func(*Settings) error) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	previous := e.store.Snapshot().Settings
	settings := previous
	if err := update(&settings); err != nil {
		return err
	}
	client := e.Client()
	live := e.Enabled && client != nil && e.ProcessAlive()
	if needsCore && e.Enabled && !live {
		return errors.New("内核未运行，无法切换 TUN")
	}
	// An inactive TUN picks up the entire configuration the next time it is enabled.
	applyLive := live && (previous.Tun || settings.Tun)
	if applyLive {
		if err := e.patchTun(client, settings); err != nil {
			return errors.Join(err, e.restoreTun(client, previous))
		}
	}
	save := func(values Settings) error {
		return e.store.Update(func(state *State) error {
			state.Settings.Tun = values.Tun
			state.Settings.TunStack = values.TunStack
			state.Settings.TunOptions = values.TunOptions
			return nil
		})
	}
	err := save(settings)
	if err == nil {
		_, err = e.writeConfig()
	}
	if err != nil {
		if applyLive {
			err = errors.Join(err, e.restoreTun(client, previous))
		}
		return errors.Join(err, save(previous))
	}
	if settings.Tun != previous.Tun {
		e.Log("info", "TUN：%s", onOffText(settings.Tun))
	} else {
		e.Log("info", "已保存 TUN 设置（%s 栈）", settings.TunStackOrDefault())
	}
	return nil
}

func (e *Engine) patchTun(client *Client, settings Settings) error {
	ctx, cancel := context.WithTimeout(e.lifecycle, 10*time.Second)
	defer cancel()
	if err := client.PatchConfigs(ctx, map[string]tunConfig{"tun": settings.tunConfig()}); err != nil {
		return fmt.Errorf("应用 TUN 设置失败：%w", err)
	}
	config, err := client.Configs(ctx)
	if err != nil {
		return fmt.Errorf("读取 TUN 状态失败：%w", err)
	}
	e.setTunActive(config.Tun.Enable)
	if config.Tun.Enable != settings.Tun {
		return errors.New("内核未能应用 TUN 设置，请检查网卡权限和内核日志")
	}
	return nil
}

func (e *Engine) setTunActive(enabled bool) {
	e.mu.Lock()
	e.tunActive = enabled
	e.mu.Unlock()
}

func (e *Engine) syncTunState(ctx context.Context, client *Client, requested bool) {
	e.setTunActive(false)
	if requested {
		config, err := client.Configs(ctx)
		if err == nil {
			e.setTunActive(config.Tun.Enable)
		}
	}
}

func (e *Engine) restoreTun(client *Client, settings Settings) error {
	if err := e.patchTun(client, settings); err != nil {
		return fmt.Errorf("恢复 TUN 设置失败：%w", err)
	}
	return nil
}
