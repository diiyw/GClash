package app

import (
	"fmt"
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
			m.lists["node-groups"].Clear()
			m.nodeGroups = nil
		case "overview":
			m.lists["overview-grid"].Clear()
			m.overviewCards = cardGrid{}
			m.overviewSelector = core.CoreProxy{}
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

// restoreUI also runs after importing a settings backup.
func (m *Mod) restoreUI() {
	ui := m.settings.UIState
	m.collapsed = make(map[string]bool)
	m.groupSort = make(map[string]string)
	for key, value := range ui {
		if strings.HasPrefix(key, "collapse.") && value == "1" {
			m.collapsed[strings.TrimPrefix(key, "collapse.")] = true
		}
		if group, ok := strings.CutPrefix(key, "nodeSort."); ok {
			m.groupSort[group] = value
		}
	}
	m.nodeSort = ui["nodeSort"]
	if !m.testing {
		m.downloadMode = ui["nodeTestMode"] == "download"
	}
	m.renderTesting()
	m.overviewGroup = ui["overviewGroup"]
	if m.settings.Tun && m.settings.TunGroup != "" {
		m.overviewGroup = m.settings.TunGroup
	}
	m.hideUnavailable = ui["hideUnavailable"] == "1"
	m.logSource = ui["logSource"]
	if m.logSource != "core" && m.logSource != "gui" {
		m.logSource = "all"
	}
	m.logLevelFilter = ui["logLevelFilter"]
	m.renderTheme()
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
	m.renderRateLines(m.engine.Snapshot())
}

func (m *Mod) renderTheme() {
	theme := "light"
	if m.settings.UIState["theme"] == "dark" {
		theme = "dark"
	}
	if root, ok := m.document.FindByID("app"); ok {
		root.SetAttribute("class", "app theme-"+theme)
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

// persistUI stores the view-only preferences of the current session.
func (m *Mod) persistUI() {
	ui := make(map[string]string, len(m.collapsed)+len(m.groupSort)+5)
	if theme := m.settings.UIState["theme"]; theme != "" {
		ui["theme"] = theme
	}
	for label := range m.collapsed {
		ui["collapse."+label] = "1"
	}
	ui["nodeSort"] = m.nodeSort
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
	if err := m.store.Update(func(state *core.State) error {
		state.Settings.UIState = ui
		return nil
	}); err != nil {
		return
	}
	m.settings.UIState = ui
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
