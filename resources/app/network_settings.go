package app

import (
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gclash/core"
)

var (
	tunStacks   = []string{"mixed", "system", "gvisor", "mips"}
	tunDNSModes = []string{"", "disabled", "native", "hijack"}
)

const proxyBypassPlaceholder = "输入域名或网段，多个地址用逗号分隔"

type networkSettingsDraft struct {
	dialog   string
	fields   map[string]string
	bypass   []string
	allowLan bool
	tun      core.TunOptions
}

func (m *Mod) openNetworkSettings(dialog string) {
	settings := m.store.Snapshot().Settings
	draft := networkSettingsDraft{dialog: dialog}
	if dialog == "sysproxy" {
		draft.allowLan = settings.AllowLan
		draft.bypass = settings.ProxyBypassEntries()
		draft.fields = map[string]string{
			"proxy-mixed-port": strconv.Itoa(settings.MixedPort),
			"proxy-bypass":     "",
		}
		m.renderSwitch("proxy-allow-lan", draft.allowLan)
	} else {
		draft.tun = settings.EffectiveTunOptions()
		mtu := ""
		if draft.tun.MTU != 0 {
			mtu = strconv.FormatUint(uint64(draft.tun.MTU), 10)
		}
		draft.fields = map[string]string{
			"tun-option-stack":  settings.TunStackOrDefault(),
			"tun-device":        draft.tun.Device,
			"tun-mtu":           mtu,
			"tun-dns-mode":      draft.tun.DNSMode,
			"tun-dns-hijack":    strings.Join(draft.tun.DNSHijack, ", "),
			"tun-route-address": strings.Join(draft.tun.RouteAddress, ", "),
			"tun-route-exclude": strings.Join(draft.tun.RouteExcludeAddress, ", "),
		}
		if row, ok := m.document.FindByID("tun-redirect-row"); ok {
			row.SetHidden(runtime.GOOS != "linux")
		}
		m.renderSwitch("tun-auto-route", draft.tun.AutoRoute)
		m.renderSwitch("tun-auto-interface", draft.tun.AutoDetectInterface)
		m.renderSwitch("tun-strict-route", draft.tun.StrictRoute)
		m.renderSwitch("tun-auto-redirect", draft.tun.AutoRedirect)
	}
	m.networkDraft = draft
	if dialog == "sysproxy" {
		m.renderProxyBypass()
	}
	for id, value := range draft.fields {
		switch id {
		case "tun-option-stack":
			m.setNetworkSelect(id, tunStacks, value)
		case "tun-dns-mode":
			m.setNetworkSelect(id, tunDNSModes, value)
		case "proxy-bypass":
			m.resetInput("proxy-bypass-slot", id, proxyBypassPlaceholder)
		default:
			if node, ok := m.document.FindByID(id); ok {
				node.SetAttribute("value", value)
			}
		}
	}
	m.networkSettingsError("")
	if node, ok := m.document.FindByID(dialog + "-settings-dialog"); ok {
		node.SetHidden(false)
	}
}

func (m *Mod) setNetworkSelect(id string, values []string, current string) {
	if node, ok := m.document.FindByID(id); ok {
		node.SetSelectedIndex(max(0, slices.Index(values, current)))
	}
}

func (m *Mod) onNetworkSettingsClick(id string) {
	draft := &m.networkDraft
	switch id {
	case "close-" + draft.dialog + "-settings", "cancel-" + draft.dialog + "-settings":
		m.closeNetworkSettings()
	case "save-" + draft.dialog + "-settings":
		if err := m.saveNetworkSettings(); err != nil {
			m.networkSettingsError(err.Error())
			return
		}
		m.closeNetworkSettings()
		m.setOverviewProxyError("")
		m.renderSwitches()
		m.refreshStatus()
	case "proxy-allow-lan":
		draft.allowLan = !draft.allowLan
		m.renderSwitch(id, draft.allowLan)
	case "add-proxy-bypass":
		if err := m.addProxyBypass(); err != nil {
			m.networkSettingsError(err.Error())
		} else {
			m.networkSettingsError("")
		}
	case "tun-auto-route":
		draft.tun.AutoRoute = !draft.tun.AutoRoute
		if !draft.tun.AutoRoute && runtime.GOOS == "linux" {
			draft.tun.AutoRedirect = false
			m.renderSwitch("tun-auto-redirect", false)
		}
		m.renderSwitch(id, draft.tun.AutoRoute)
	case "tun-auto-interface":
		draft.tun.AutoDetectInterface = !draft.tun.AutoDetectInterface
		m.renderSwitch(id, draft.tun.AutoDetectInterface)
	case "tun-strict-route":
		draft.tun.StrictRoute = !draft.tun.StrictRoute
		m.renderSwitch(id, draft.tun.StrictRoute)
	case "tun-auto-redirect":
		draft.tun.AutoRedirect = !draft.tun.AutoRedirect
		if draft.tun.AutoRedirect {
			draft.tun.AutoRoute = true
			m.renderSwitch("tun-auto-route", true)
		}
		m.renderSwitch(id, draft.tun.AutoRedirect)
	default:
		if strings.HasPrefix(id, "remove-proxy-bypass-") {
			index := indexSuffix(id, "remove-proxy-bypass-")
			if index >= 0 && index < len(draft.bypass) {
				draft.bypass = slices.Delete(draft.bypass, index, index+1)
				m.renderProxyBypass()
			}
		}
	}
}

func (m *Mod) saveNetworkSettings() error {
	draft := &m.networkDraft
	if draft.dialog == "sysproxy" {
		port, err := strconv.Atoi(strings.TrimSpace(draft.fields["proxy-mixed-port"]))
		if err != nil {
			return errors.New("混合端口应为 1 到 65535 之间的整数")
		}
		if err := m.addProxyBypass(); err != nil {
			return err
		}
		if err := m.engine.SetSystemProxyOptions(port, draft.allowLan, strings.Join(draft.bypass, ",")); err != nil {
			return err
		}
		m.setPort, m.setAllowLan = strconv.Itoa(port), draft.allowLan
		m.renderSettingsForm()
		return nil
	}

	options := draft.tun
	options.Device = strings.TrimSpace(draft.fields["tun-device"])
	options.MTU = 0
	if value := strings.TrimSpace(draft.fields["tun-mtu"]); value != "" {
		mtu, err := strconv.ParseUint(value, 10, 32)
		if err != nil || mtu == 0 {
			return errors.New("MTU 应为正整数，留空可使用内核默认值")
		}
		options.MTU = uint32(mtu)
	}
	options.DNSMode = draft.fields["tun-dns-mode"]
	options.DNSHijack = splitNetworkList(draft.fields["tun-dns-hijack"])
	options.RouteAddress = splitNetworkList(draft.fields["tun-route-address"])
	options.RouteExcludeAddress = splitNetworkList(draft.fields["tun-route-exclude"])
	return m.engine.SetTunOptions(draft.fields["tun-option-stack"], &options)
}

func (m *Mod) addProxyBypass() error {
	draft := &m.networkDraft
	if draft.fields["proxy-bypass"] == "" {
		return nil
	}
	entries, err := core.ParseSystemProxyBypass(draft.fields["proxy-bypass"])
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !slices.Contains(draft.bypass, entry) {
			draft.bypass = append(draft.bypass, entry)
		}
	}
	draft.fields["proxy-bypass"] = ""
	m.resetInput("proxy-bypass-slot", "proxy-bypass", proxyBypassPlaceholder)
	m.renderProxyBypass()
	return nil
}

func (m *Mod) renderProxyBypass() {
	list := m.lists["proxy-bypass-list"]
	list.Clear()
	for index, entry := range m.networkDraft.bypass {
		chip := m.templates["proxy-bypass-chip-template"].Clone()
		label, _ := chip.FindByID("proxy-bypass-chip-text")
		remove, _ := chip.FindByID("proxy-bypass-chip-remove")
		label.SetText(entry)
		label.SetAttribute("title", entry)
		remove.SetAttribute("id", "remove-proxy-bypass-"+strconv.Itoa(index))
		remove.SetAttribute("aria-label", "删除绕过地址 "+entry)
		remove.SetAttribute("title", "删除 "+entry)
		releaseIDs(chip, label)
		list.Append(chip)
	}
	if empty, ok := m.document.FindByID("proxy-bypass-empty"); ok {
		empty.SetHidden(len(m.networkDraft.bypass) != 0)
	}
}

func splitNetworkList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '，' || unicode.IsSpace(r)
	})
}

func (m *Mod) closeNetworkSettings() {
	if node, ok := m.document.FindByID(m.networkDraft.dialog + "-settings-dialog"); ok {
		node.SetHidden(true)
	}
	m.networkDraft = networkSettingsDraft{}
}

func (m *Mod) networkSettingsError(message string) {
	if node, ok := m.document.FindByID(m.networkDraft.dialog + "-settings-error"); ok {
		node.SetText(message)
		node.SetHidden(message == "")
	}
}
