package app

import "gclash/core"

func (m *Mod) manageTunComponent() {
	component := m.engine.TunComponentStatus()
	if !component.Supported {
		return
	}
	if component.Installed {
		m.runTunAction("正在卸载…", m.engine.UninstallTunComponent)
	} else {
		m.runTunAction("正在安装…", m.engine.InstallTunComponent)
	}
}

// Authorization can take several minutes. Only the UI thread touches DOM
// state and duplicate clicks must never produce a second prompt.
func (m *Mod) runTunAction(progress string, action func() error) {
	if m.session.TunResult != nil {
		return
	}
	done := make(chan error, 1)
	m.session.TunResult, m.session.TunProgress = done, progress
	m.setOverviewProxyError("")
	m.renderTunStatus(m.engine.Snapshot())
	wake := m.wakeTun
	go func() {
		done <- action()
		if wake != nil {
			wake()
		}
	}()
}

func (m *Mod) pollTunAction() {
	select {
	case err := <-m.session.TunResult:
		m.session.TunResult, m.session.TunProgress = nil, ""
		if err != nil {
			m.engine.Log("error", "TUN：%v", err)
			m.setOverviewProxyError(err.Error())
		}
		m.renderSwitches()
		if m.engine.Snapshot().Tun && m.settings.TunGroup != "" {
			m.overviewGroup = m.settings.TunGroup
		}
		m.renderOverviewProxy()
		m.refreshStatus()
	default:
	}
}

func (m *Mod) renderTunStatus(status core.Status) {
	component := m.engine.TunComponentStatus()
	m.renderTakeover("tun", status.Tun)
	if button, ok := m.document.FindByID("tun-component"); ok {
		button.SetHidden(!component.Supported)
		if component.Supported {
			label, icon := "安装 TUN 组件", "icons/tun-install.svg"
			if component.Installed {
				label, icon = "卸载 TUN 组件", "icons/tun-uninstall.svg"
			}
			button.SetAttribute("aria-label", label)
			button.SetAttribute("title", label)
			if img, ok := button.FindByID("tun-component-icon"); ok {
				img.SetAttribute("src", icon)
			}
		}
	}
	if component.Supported {
		for _, id := range []string{"tun-component", "toggle-tun", "open-tun-settings", "tun-stack"} {
			if node, ok := m.document.FindByID(id); ok {
				setDisabled(node, m.session.TunResult != nil)
			}
		}
	}
	if node, ok := m.document.FindByID("tun-hint"); ok {
		// Wide layouts already show the enabled state next to the switch.
		if status.Tun && m.session.TunProgress == "" {
			node.SetAttribute("data-redundant", "")
		} else {
			node.RemoveAttribute("data-redundant")
		}
		node.SetText(tunHint(component, status, m.settings.Tun, m.session.TunProgress))
	}
}

func tunHint(component core.TunComponentStatus, status core.Status, requested bool, progress string) string {
	switch {
	case progress != "":
		return progress
	case status.Tun:
		return "已开启"
	case component.Supported && !component.Installed:
		return "首次开启需授权安装"
	case component.Installed && !component.Ready:
		return "组件异常，开启可修复"
	case requested && status.Running:
		return "未生效，请检查日志"
	case component.Ready:
		return "组件已安装"
	default:
		return "需要管理员权限"
	}
}
