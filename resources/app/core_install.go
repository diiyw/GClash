package app

import (
	"runtime"
	"strconv"

	"gclash/core"
	"gclash/internal/desktop"
	"gclash/internal/emoji"
)

// installCore starts the automatic download of a core build for this platform.
// It runs in the background: Update polls the installer and renders progress.
func (m *Mod) installCore() {
	if !m.session.StartInstall() {
		return
	}
	m.setPageStatus("set-status", "正在下载 mihomo 内核…")
	m.renderCoreInstall()
}

// finishInstall displays the result in the current window.
func (m *Mod) finishInstall(result desktop.InstallResult) {
	m.session.Installing = false
	if result.Err != nil {
		m.setPageStatus("set-status", "内核安装失败："+result.Err.Error())
		m.renderCoreInstall()
		return
	}
	if state := m.engine.Installer().Status(); state.Failed {
		m.setPageStatus("set-status", "内核安装失败："+state.Message)
		m.renderCoreInstall()
		return
	}
	if result.Version != "" {
		m.session.CoreVersion = result.Version
	}
	m.renderCoreVersion()
	if result.ApplyErr != nil {
		m.setPageStatus("set-status", "内核已安装，但启动失败："+result.ApplyErr.Error())
		m.renderCoreInstall()
		return
	}
	if state := m.engine.Installer().Status(); state.Reused {
		m.setPageStatus("set-status", "内核 "+state.Version+" 已存在，未重复下载")
	} else {
		m.setPageStatus("set-status", "内核已安装并启动")
	}
	m.refreshStatus()
	m.renderCoreInstall()
}

// renderCoreInstall paints the download banner, the progress bar and the
// install button state.
func (m *Mod) renderCoreInstall() {
	state := m.engine.Installer().Status()
	visible := m.session.Installing || state.Failed
	if node, ok := m.document.FindByID("core-progress-box"); ok {
		node.SetHidden(!visible)
	}
	if node, ok := m.document.FindByID("core-progress-text"); ok {
		text := state.Stage
		if state.Message != "" {
			text = state.Stage + "：" + state.Message
		}
		node.SetText(emoji.Display(text))
	}
	if node, ok := m.document.FindByID("core-progress-percent"); ok {
		node.SetText(strconv.Itoa(int(state.Percent)) + "%")
	}
	if node, ok := m.document.FindByID("core-progress-bar"); ok {
		node.SetAttribute("style", "width:"+strconv.FormatFloat(state.Percent, 'f', 1, 64)+"%")
	}
	if node, ok := m.document.FindByID("core-progress"); ok {
		class := "progress"
		switch {
		case state.Failed:
			class = "progress failed"
		case state.Finished:
			class = "progress done"
		}
		node.SetAttribute("class", class)
	}
	// The banner stays visible while the core is missing, including during the
	// download, so the first launch explains what is happening at the top of
	// the window and not only inside the settings card.
	missing := m.engine.MissingCore()
	if node, ok := m.document.FindByID("core-banner"); ok {
		node.SetHidden(!missing)
	}
	if node, ok := m.document.FindByID("core-banner-text"); ok {
		switch {
		case m.session.Installing:
			node.SetText("正在下载 mihomo 内核 " + platformLabel() + "：" + progressText(state))
		case state.Failed:
			node.SetText(emoji.Display("内核安装失败：" + state.Message))
		default:
			node.SetText("未检测到 mihomo 内核，可自动下载 " + platformLabel() + " 版本")
		}
	}
	for _, id := range []string{"core-install", "core-install-banner"} {
		node, ok := m.document.FindByID(id)
		if !ok {
			continue
		}
		switch {
		case m.session.Installing:
			node.SetText("下载中…")
			node.SetAttribute("class", "ghost")
		case state.Failed:
			node.SetText("重试安装")
			node.SetAttribute("class", "primary")
		case !missing:
			// A working core is already there; the button is an upgrade
			// path, and a same-version download would be skipped anyway.
			node.SetText("检查更新")
			node.SetAttribute("class", "ghost")
		default:
			node.SetText("下载安装内核")
			node.SetAttribute("class", "primary")
		}
	}
}

// progressText renders the stage of the running install.
func progressText(state core.InstallState) string {
	text := state.Stage
	if state.Message != "" && state.Message != state.Stage {
		text += " · " + state.Message
	}
	return text + " · " + strconv.Itoa(int(state.Percent)) + "%"
}

// platformLabel names the build GClash would download.
func platformLabel() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}

// renderCoreVersion writes the engine label in the sidebar.
func (m *Mod) renderCoreVersion() {
	version := m.session.CoreVersion
	if live := m.engine.RuntimeVersion(); live != "" {
		version = live
	}
	if node, ok := m.document.FindByID("core-version"); ok {
		if m.settings.Desktop.Language == "en" && version != "" {
			node.SetText("MIHOMO " + version)
		} else {
			node.SetText(m.tr(core.Banner(version)))
		}
	}
}

// redetectCore re-reads the version banner from the configured binary.
func (m *Mod) redetectCore() {
	version, err := m.engine.DetectVersion()
	if err != nil {
		m.session.CoreVersion = ""
		m.renderCoreVersion()
		m.setPageStatus("set-status", err.Error())
		return
	}
	m.session.CoreVersion = version
	m.renderCoreVersion()
	m.setPageStatus("set-status", "已检测到 mihomo 内核 "+version)
}
