package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gclash/core"
	"gclash/internal/autostart"
	"gclash/internal/desktop"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix/module"
)

type dnsResult struct {
	answers []core.DNSAnswer
	err     error
}

// dnsRecordType names the common resource-record numbers mihomo reports. The
// numeric value stays visible for types outside this table.
func dnsRecordType(kind uint16) string {
	switch kind {
	case 1:
		return "A"
	case 2:
		return "NS"
	case 5:
		return "CNAME"
	case 12:
		return "PTR"
	case 28:
		return "AAAA"
	case 65:
		return "HTTPS"
	default:
		return fmt.Sprintf("TYPE%d", kind)
	}
}

// importConfig restores a pasted backup document and re-applies everything:
// settings, nodes, subscriptions, rule sources and the UI state.
func (m *Mod) importConfig() {
	payload := strings.TrimSpace(m.importDraft)
	if payload == "" {
		m.setStatus("请先粘贴备份 JSON")
		return
	}
	if err := m.store.WriteBackup(); err != nil {
		m.setStatus("导入前备份失败：" + err.Error())
		return
	}
	if err := m.engine.UpdateConfig(func(draft *core.Store) error { return draft.ImportJSON([]byte(payload)) }); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.restoreProfileRoot()
	m.applySettingsDraft(m.settings)
	m.restoreUI()
	m.setStatus("备份已导入并应用")
	m.importDraft = ""
	m.resetInput("config-import-slot", "config-import", "粘贴备份 JSON 后点击导入恢复")
	m.renderSettingsForm()
	m.renderAll()
}

func (m *Mod) applySettingsDraft(settings core.Settings) {
	m.setPort = strconv.Itoa(settings.MixedPort)
	m.setControl = settings.Controller
	m.setSecret = settings.Secret
	m.setLog = settings.LogLevel
	m.setTestURL = settings.TestURL
	m.setTimeout = strconv.Itoa(settings.TestTimeout)
	m.setCore = settings.CoreBinary
	m.setAllowLan = settings.AllowLan
	m.setIPv6 = settings.IPv6
	m.setUnified = settings.UnifiedDelay
	m.setFollow = !settings.DisableAutoFollow
	m.setAutoClose = !settings.DisableAutoClose
	m.setAutoDelay = settings.AutoDelay
	m.setAutoDelayMinutes = strconv.Itoa(settings.AutoDelayMinutes)
}

func (m *Mod) saveSettings() {
	port, err := strconv.Atoi(strings.TrimSpace(m.setPort))
	if err != nil || port < 1 || port > 65535 {
		m.setStatus("请在「网络」中填写 1 到 65535 之间的混合端口")
		return
	}
	timeout, err := strconv.Atoi(strings.TrimSpace(m.setTimeout))
	if err != nil || timeout <= 0 || timeout > 32767 {
		m.setStatus("请在「网络」中填写 1 到 32767 之间的超时时间（毫秒）")
		return
	}
	controller := strings.TrimSpace(m.setControl)
	if controller == "" {
		controller = core.DefaultSettings().Controller
	}
	testURL := strings.TrimSpace(m.setTestURL)
	if testURL == "" {
		testURL = core.DefaultSettings().TestURL
	}
	if !core.ValidTestURL(testURL) {
		m.setStatus("请在「网络」中填写有效的 HTTP 或 HTTPS 测试地址")
		return
	}
	minutes, err := strconv.Atoi(strings.TrimSpace(m.setAutoDelayMinutes))
	if err != nil || minutes < 1 {
		if m.setAutoDelay {
			m.setStatus("请填写大于 0 的自动检测间隔（分钟）")
			return
		}
		minutes = core.DefaultSettings().AutoDelayMinutes
	}
	// Snapshot the form on the UI thread and merge only those fields into
	// the latest settings when the engine acquires its configuration lock.
	engine := m.engine
	secret, level, binary := strings.TrimSpace(m.setSecret), strings.TrimSpace(m.setLog), strings.TrimSpace(m.setCore)
	lan, ipv6, unified := m.setAllowLan, m.setIPv6, m.setUnified
	follow, closeConnections, autoDelay := m.setFollow, m.setAutoClose, m.setAutoDelay
	m.startOperation(desktop.SaveSettings, func() error {
		return engine.EditSettings(func(settings *core.Settings) {
			settings.MixedPort = port
			settings.TestTimeout = timeout
			settings.Controller = controller
			settings.Secret = secret
			if level != "" {
				settings.LogLevel = level
			}
			settings.TestURL = testURL
			settings.AllowLan = lan
			settings.IPv6 = ipv6
			settings.UnifiedDelay = unified
			settings.DisableAutoFollow = !follow
			settings.DisableAutoClose = !closeConnections
			settings.AutoDelay = autoDelay
			settings.AutoDelayMinutes = minutes
			settings.CoreBinary = binary
		})
	})
}

func (m *Mod) renderSwitches() {
	m.settings = m.store.SettingsSnapshot()
	m.setSelectValue("tun-stack", tunStacks, m.settings.TunStackOrDefault())
	m.renderSwitch("set-lan", m.setAllowLan)
	m.renderSwitch("set-ipv6", m.setIPv6)
	m.renderSwitch("set-unified", m.setUnified)
	m.renderSwitch("set-follow", m.setFollow)
	m.renderSwitch("set-auto-close", m.setAutoClose)
	m.renderAutoDelaySwitch()
}

func (m *Mod) renderSwitch(id string, on bool) {
	node, ok := m.document.FindByID(id)
	if ok {
		setSwitch(node, on)
	}
}

func setSwitch(node module.HTMLNode, on bool) {
	class := "switch"
	if on {
		class = "switch on"
	}
	node.SetAttribute("class", class)
	node.SetAttribute("aria-checked", strconv.FormatBool(on))
}

func (m *Mod) renderSettingsSection() {
	if m.settingsTab == "" {
		m.settingsTab = "general"
	}
	for _, name := range []string{"general", "network", "core"} {
		selected := name == m.settingsTab
		panel, _ := m.document.FindByID("settings-" + name)
		panel.SetHidden(!selected)
		tab, _ := m.document.FindByID("settings-tab-" + name)
		class := "pill"
		if selected {
			class += " active"
		}
		tab.SetAttribute("class", class)
		tab.SetAttribute("aria-pressed", strconv.FormatBool(selected))
	}
	m.renderSettingsHint()
}

func (m *Mod) settingsEdited() {
	m.setPageStatus("set-status", "")
	m.renderSettingsHint()
}

// Only network and core fields need saving. The other preferences apply immediately.
func (m *Mod) renderSettingsHint() {
	s := m.settings
	dirty := m.setPort != strconv.Itoa(s.MixedPort) || m.setControl != s.Controller ||
		m.setLog != s.LogLevel || m.setSecret != s.Secret || m.setTestURL != s.TestURL ||
		m.setTimeout != strconv.Itoa(s.TestTimeout) || m.setAllowLan != s.AllowLan ||
		m.setIPv6 != s.IPv6 || m.setUnified != s.UnifiedDelay || m.setFollow != !s.DisableAutoFollow ||
		m.setAutoDelay != s.AutoDelay || m.setAutoDelayMinutes != strconv.Itoa(s.AutoDelayMinutes) ||
		m.setAutoClose != !s.DisableAutoClose || m.setCore != s.CoreBinary
	save, _ := m.document.FindByID("set-save")
	save.SetHidden(m.settingsTab == "general" && !dirty)
	hint, _ := m.document.FindByID("settings-hint")
	if !dirty {
		hint.RemoveAttribute("data-dirty")
	}
	switch {
	case dirty:
		hint.SetAttribute("data-dirty", "")
		hint.SetText(m.tr("有未保存的更改"))
	case m.settingsTab == "network":
		hint.SetText(m.tr("网络配置保存后生效"))
	case m.settingsTab == "core":
		hint.SetText(m.tr("内核路径保存后生效"))
	default:
		hint.SetText("")
	}
}

func (m *Mod) renderSettingsForm() {
	m.renderSettingsSection()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetAttribute("value", value)
		}
	}
	set("set-port", m.setPort)
	set("set-controller", m.setControl)
	set("set-secret", m.setSecret)
	set("set-log", m.setLog)
	set("set-test-url", m.setTestURL)
	set("set-timeout", m.setTimeout)
	set("set-auto-delay-minutes", m.setAutoDelayMinutes)
	set("set-core", m.setCore)
	m.renderSwitch("set-lan", m.setAllowLan)
	m.renderSwitch("set-ipv6", m.setIPv6)
	m.renderSwitch("set-unified", m.setUnified)
	m.renderSwitch("set-follow", m.setFollow)
	m.renderSwitch("set-auto-close", m.setAutoClose)
	m.renderAutoDelaySwitch()
	m.renderTrafficSwitch()
	m.renderDesktopSettings()
	m.updateAutostart(false)
}

func (m *Mod) setSelectValue(id string, values []string, current string) {
	if node, ok := m.document.FindByID(id); ok {
		node.SetSelectedIndex(max(0, slices.Index(values, current)))
	}
}

func (m *Mod) renderDesktopSettings() {
	d := m.settings.Desktop
	m.setSelectValue("desk-language", []string{"zh", "en"}, d.Language)
	m.setSelectValue("desk-accent", []string{"blue", "jade", "violet"}, d.Accent)
	m.renderSwitch("desk-silent", d.Silent)
	m.renderSwitch("desk-speed", d.TraySpeed)
}

// Desktop preferences apply independently of any pending network or core edits.
func (m *Mod) updateDesktop(id, value string) {
	old := m.store.SettingsSnapshot().Desktop
	d := old
	switch id {
	case "desk-language":
		d.Language = value
	case "desk-accent":
		d.Accent = value
	case "desk-silent":
		d.Silent = !old.Silent
	case "desk-speed":
		d.TraySpeed = !old.TraySpeed
	}
	if d == old {
		return
	}
	defer m.renderDesktopSettings()
	if err := m.store.Update(func(s *core.State) error {
		s.Settings.Desktop = d
		return nil
	}); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.settings.Desktop = d
	m.engine.NotifyProxyChange()
	if d.Accent != old.Accent {
		m.renderTheme()
	}
	if d.Language != old.Language {
		m.localize()
		m.renderCounters()
		m.refreshStatus()
	}
	m.settingsEdited()
}

// Startup is a per-user OS setting. Apply it immediately, without saving
// unrelated form drafts or reloading mihomo.
func (m *Mod) updateAutostart(toggle bool) {
	enabled, err := autostart.Enabled()
	if err == nil && toggle {
		if err = autostart.SetEnabled(!enabled); err == nil {
			enabled = !enabled
		}
	}
	m.renderSwitch("set-autostart", enabled)
	if status, ok := m.document.FindByID("autostart-error"); ok {
		status.SetHidden(err == nil)
		if err != nil {
			status.SetText(emoji.Display("无法设置开机启动：" + err.Error()))
		}
	}
}

func (m *Mod) renderAutoDelaySwitch() {
	m.renderSwitch("set-auto-delay", m.setAutoDelay)
	if input, ok := m.document.FindByID("set-auto-delay-minutes"); ok {
		setDisabled(input, !m.setAutoDelay)
	}
}
