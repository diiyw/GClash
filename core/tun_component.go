package core

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"time"

	"gclash/internal/tunhelper"
)

// exec.Cmd.ExtraFiles starts at descriptor 3 in the child. It is only valid
// for this particular process, never part of the user's saved settings.
const tunChildFD = 3

type tunComponent struct {
	bridge             bool
	installed, ready   func() bool
	install, uninstall func(context.Context) error
	open               func(context.Context, tunhelper.Request) (*os.File, net.Conn, error)
}

type TunComponentStatus struct {
	Supported, Installed, Ready bool
}

func (e *Engine) TunComponentStatus() TunComponentStatus {
	if e.tunComponent == nil || !e.Enabled {
		return TunComponentStatus{}
	}
	return TunComponentStatus{Supported: true, Installed: e.tunComponent.installed(), Ready: e.tunComponent.ready()}
}

// InstallTunComponent is only invoked by explicit UI actions, never on startup.
func (e *Engine) InstallTunComponent() error {
	status := e.TunComponentStatus()
	if !status.Supported {
		return errors.New("当前环境不支持安装 TUN 组件")
	}
	if status.Ready {
		return nil
	}
	if err := e.tunComponent.install(e.lifecycle); err != nil {
		return err
	}
	e.Log("info", "已安装 TUN 组件")
	return nil
}

func (e *Engine) UninstallTunComponent() error {
	if !e.TunComponentStatus().Supported {
		return errors.New("当前环境不支持卸载 TUN 组件")
	}
	// Keep the running tunnel intact if the user cancels authorization.
	if err := e.tunComponent.uninstall(e.lifecycle); err != nil {
		return err
	}
	if e.store.SettingsSnapshot().Tun || e.Snapshot().Tun {
		if err := e.SetTun(false); err != nil {
			// Removal revoked the component. A controller that cannot close
			// the device must not keep either the descriptor or the preference.
			return e.resetRemovedTun(err)
		}
	}
	e.Log("info", "已卸载 TUN 组件")
	return nil
}

func (e *Engine) resetRemovedTun(cause error) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	e.Log("warn", "组件已卸载，正在重启内核以释放网卡：%v", cause)
	err := e.store.Update(func(state *State) error {
		state.Settings.Tun = false
		return nil
	})
	_ = e.stopCore()
	return errors.Join(err, e.apply())
}

// SetTunWithInstall may request installation on the first explicit enable.
func (e *Engine) SetTunWithInstall(enable bool) error {
	if enable && e.TunComponentStatus().Supported {
		if !e.ProcessAlive() {
			return errors.New("内核未运行，无法开启 TUN")
		}
		if _, err := deviceRequest(e.store.SettingsSnapshot()); err != nil {
			return err
		}
		if err := e.InstallTunComponent(); err != nil {
			return err
		}
	}
	return e.SetTun(enable)
}

func deviceRequest(s Settings) (tunhelper.Request, error) {
	options := s.EffectiveTunOptions()
	r := tunhelper.Request{Device: options.Device, MTU: options.MTU, AutoRoute: options.AutoRoute, StrictRoute: options.StrictRoute, DNSMode: options.DNSMode, IPv6: s.IPv6}
	parse := func(values []string, dest *[]netip.Prefix) error {
		for _, value := range values {
			p, err := netip.ParsePrefix(value)
			if err != nil {
				return err
			}
			*dest = append(*dest, p)
		}
		return nil
	}
	if err := parse(options.RouteAddress, &r.Include); err != nil {
		return r, err
	}
	if err := parse(options.RouteExcludeAddress, &r.Exclude); err != nil {
		return r, err
	}
	return r, r.Validate()
}

// A new utun descriptor can only be inherited at exec. Turning TUN off can
// still use the live API. Keep the system proxy in place during the restart.
func (e *Engine) applyComponentTun(client *Client, settings Settings) error {
	if !e.tunComponent.bridge && !settings.Tun && e.ProcessAlive() {
		if err := e.patchTun(client, settings); err != nil {
			return err
		}
		if e.proc.tunSession != nil {
			_ = e.proc.tunSession.Close()
			e.proc.tunSession = nil
		}
		return nil
	}
	state := e.store.Snapshot()
	state.Settings = settings
	path, err := e.writeRuntimeConfig(state)
	if err != nil {
		return err
	}
	if err := e.stopChild(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.lifecycle, 30*time.Second)
	defer cancel()
	if err := e.start(ctx, client, path, settings); err != nil {
		return err
	}
	e.syncTunState(ctx, client, settings.Tun)
	if settings.Tun && !e.Snapshot().Tun {
		return errors.New("内核未能接管 TUN 网卡，请检查内核版本和日志")
	}
	return nil
}
