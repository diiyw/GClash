package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gclash/core"

	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene"
)

// navItem is one sidebar entry: the view it opens, its button and the SVG it
// carries. Each theme has its own active icon colour.
type navItem struct {
	view string
	id   string
	icon string
}

var navItems = []navItem{
	{"overview", "nav-overview", "nav-overview"},
	{"nodes", "nav-nodes", "nav-nodes"},
	{"subscriptions", "nav-subs", "nav-subs"},
	{"rules", "nav-rules", "nav-rules"},
	{"traffic", "nav-traffic", "nav-traffic"},
	{"logs", "nav-logs", "nav-logs"},
	{"settings", "nav-settings", "nav-settings"},
}

func (m *Mod) showView(view string) {
	if view != m.currentView {
		m.closeRuleMenu()
		m.closeNodeMenu()
		m.selectRule(-1)
		switch m.currentView {
		case "rules":
			m.lists["rule-list"].Clear()
			m.rules = ruleTable{}
		case "nodes":
			if m.nodeScroll.dirty {
				m.persistUI()
			}
			m.lists["node-groups"].Clear()
			m.nodeGroups = nil
			m.reveal = nil
		case "overview":
			m.lists["overview-grid"].Clear()
			m.overviewCards = cardGrid{}
			m.autoDelay.stop()
		case "traffic":
			m.lists["traffic-list"].Clear()
			if pane, ok := m.document.FindByID("traffic-scroll"); ok {
				pane.RemoveAttribute("data-rows-fit")
			}
			m.trafficTable = trafficTable{}
		}
	}
	m.currentView = view
	stats, _ := m.document.FindByID("net-stats")
	stats.SetHidden(view == "overview")
	views := map[string]string{
		"overview": "view-overview", "nodes": "view-nodes",
		"subscriptions": "view-subs", "rules": "view-rules", "traffic": "view-traffic",
		"logs": "view-logs", "settings": "view-settings",
	}
	for name, id := range views {
		if node, ok := m.document.FindByID(id); ok {
			node.SetHidden(name != view)
		}
	}
	m.renderNavigation()
	switch view {
	case "overview":
		m.renderRateLines(m.engine.Snapshot())
	case "logs":
		m.renderLogs()
	case "rules":
		if m.ruleSourcesOpen {
			m.renderRuleProviderStatus()
		}
		m.renderRuleViews()
	case "traffic":
		m.renderTraffic()
	case "settings":
		m.renderSettingsForm()
	}
}

func (m *Mod) renderNavigation() {
	activeSuffix := "-active-light"
	if m.settings.UIState["theme"] == "dark" {
		activeSuffix = "-active"
	}
	for _, nav := range navItems {
		node, ok := m.document.FindByID(nav.id)
		if !ok {
			continue
		}
		class, suffix := "nav", ""
		if nav.view == m.currentView {
			class, suffix = "nav active", activeSuffix
		}
		node.SetAttribute("class", class)
		// The rasterizer bakes the SVG paint in, so the accent variant is a
		// separate file and only the source swaps.
		if image, ok := m.document.FindByID(nav.id + "-icon"); ok {
			image.SetAttribute("src", "icons/"+nav.icon+suffix+".svg")
		}
	}
}

func (m *Mod) restoreGroupUI(ui map[string]string) {
	m.nodeScroll = nodeScrollState{}
	if raw := ui["nodeScroll"]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &m.nodeScroll.saved)
	}
	m.collapsed = make(map[string]bool)
	m.groupSort = make(map[string]string)
	m.groupOptions = make(map[string]groupOptions)
	m.nodeSort = ui["nodeSort"]
	m.overviewGroup = ui["overviewGroup"]
	for key, value := range ui {
		if label, ok := strings.CutPrefix(key, "collapse."); ok {
			m.collapsed[label] = value == "1"
		}
		if group, ok := strings.CutPrefix(key, "nodeSort."); ok {
			m.groupSort[group] = value
		}
		if group, ok := strings.CutPrefix(key, "nodeOptions."); ok {
			var options groupOptions
			if json.Unmarshal([]byte(value), &options) == nil {
				m.groupOptions[group] = options
			}
		}
	}
}

// restoreUI also runs after importing a settings backup.
func (m *Mod) restoreUI() {
	ui := m.settings.UIState
	m.restoreGroupUI(ui)
	m.overviewSort, _ = strconv.Atoi(ui["overviewSort"])
	if m.overviewSort < 0 || m.overviewSort >= len(nodeSortOptions) {
		m.overviewSort = 0
	}
	if !m.testing {
		m.downloadMode = ui["nodeTestMode"] == "download"
	}
	m.renderTesting()
	m.hideUnavailable = ui["hideUnavailable"] == "1"
	m.logSource = ui["logSource"]
	if m.logSource != "core" && m.logSource != "gui" {
		m.logSource = "all"
	}
	m.logLevelFilter = ui["logLevelFilter"]
	m.renderTheme()
	m.localize()
}

func (m *Mod) setTheme(theme string) {
	if err := m.store.Update(func(state *core.State) error {
		if state.Settings.UIState == nil {
			state.Settings.UIState = make(map[string]string)
		}
		state.Settings.UIState["theme"] = theme
		return nil
	}); err != nil {
		m.setStatus("主题保存失败：" + err.Error())
		return
	}
	m.settings.UIState = m.store.SettingsSnapshot().UIState
	m.renderTheme()
	m.localize()
	m.renderRateLines(m.engine.Snapshot())
}

func (m *Mod) renderTheme() {
	theme := "light"
	if m.settings.UIState["theme"] == "dark" {
		theme = "dark"
	}
	if root, ok := m.document.FindByID("app"); ok {
		classes := "app theme-" + theme
		if accent := m.settings.Desktop.Accent; accent == "jade" || accent == "violet" {
			classes += " accent-" + accent
		}
		root.SetAttribute("class", classes)
	}
	primarySuffix := ".svg"
	if theme == "dark" && (m.settings.Desktop.Accent == "" || m.settings.Desktop.Accent == "blue") {
		primarySuffix = "-dark.svg"
	}
	if icon, ok := m.document.FindByID("set-save-icon"); ok {
		icon.SetAttribute("src", "icons/save"+primarySuffix)
	}
	if icon, ok := m.document.FindByID("check-run-icon"); ok {
		icon.SetAttribute("src", "icons/check-refresh"+primarySuffix)
	}
	m.renderNavigation()
	for _, name := range []string{"light", "dark"} {
		if button, ok := m.document.FindByID("theme-" + name); ok {
			class := "pill"
			if name == theme {
				class += " active"
			}
			button.SetAttribute("class", class)
			button.SetAttribute("aria-pressed", strconv.FormatBool(name == theme))
		}
	}
}

func (m *Mod) uiState() map[string]string {
	ui := make(map[string]string, len(m.collapsed)+len(m.groupSort)+5)
	if theme := m.settings.UIState["theme"]; theme != "" {
		ui["theme"] = theme
	}
	if len(m.nodeScroll.saved) != 0 {
		if data, err := json.Marshal(m.nodeScroll.saved); err == nil {
			ui["nodeScroll"] = string(data)
		}
	}
	for label, collapsed := range m.collapsed {
		key := "collapse." + label
		ui[key] = "0"
		if collapsed {
			ui[key] = "1"
		}
	}
	for group, options := range m.groupOptions {
		if options != (groupOptions{}) {
			if data, err := json.Marshal(options); err == nil {
				ui["nodeOptions."+group] = string(data)
			}
		}
	}
	ui["nodeSort"] = m.nodeSort
	ui["overviewSort"] = strconv.Itoa(m.overviewSort)
	for group, order := range m.groupSort {
		ui["nodeSort."+group] = order
	}
	if m.downloadMode {
		ui["nodeTestMode"] = "download"
	}
	if m.overviewGroup != "" {
		ui["overviewGroup"] = m.overviewGroup
	}
	if m.hideUnavailable {
		ui["hideUnavailable"] = "1"
	}
	ui["logSource"] = m.logSource
	ui["logLevelFilter"] = m.logLevelFilter
	return ui
}

// An open dialog or old card can outlive a background profile change.
func (m *Mod) updateProfile(edit func(*core.State) error) error {
	return m.store.Update(func(state *core.State) error {
		if !slices.Equal(m.profileIDs, state.ActiveProfiles()) {
			return fmt.Errorf("订阅已经切换，请重新操作")
		}
		return edit(state)
	})
}

// persistUI stores the view-only preferences of the current session.
func (m *Mod) persistUI() {
	ui := m.uiState()
	if err := m.updateProfile(func(state *core.State) error {
		state.Settings.UIState = ui
		return nil
	}); err != nil {
		return
	}
	m.settings.UIState = ui
	m.nodeScroll.dirty = false
}

func (m *Mod) positionContextMenu(menu module.HTMLNode, x, y, height float32) {
	if root, ok := m.document.FindByID("app"); ok {
		if box, ok := root.Bounds(); ok {
			x = max(0, min(x-box.X, box.Width-150))
			y = max(0, min(y-box.Y, box.Height-height))
		}
	}
	menu.SetAttribute("style", fmt.Sprintf("left:%gpx;top:%gpx", x, y))
}

func (m *Mod) updateWindowLayout(c *module.Context) {
	content := c.Content()
	if viewport, ok := content.Resource[scene.ViewportSize](); ok && viewport != m.viewport {
		if m.viewport.Width > 0 {
			m.closeNodeMenu()
			m.closeRuleMenu()
		}
		m.viewport = viewport
	}
}
