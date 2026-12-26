package app

import (
	"net/url"
	"slices"
	"strconv"

	"gclash/core"
	"gclash/internal/emoji"
)

func (m *Mod) setMode(mode core.Mode) {
	if err := m.engine.SetMode(mode); err != nil {
		m.setOverviewProxyError("切换模式失败：" + err.Error())
		return
	}
	m.settings.Mode = mode
	m.setOverviewProxyError("")
	m.setStatus("代理模式已切换为" + modeLabel(mode))
}

func modeLabel(mode core.Mode) string {
	switch mode {
	case core.ModeGlobal:
		return "全局"
	case core.ModeDirect:
		return "直连"
	default:
		return "规则"
	}
}

func (m *Mod) toggleSystemProxy() {
	next := !m.engine.Snapshot().SystemProxy
	if err := m.engine.SetSystemProxy(next); err != nil {
		m.setOverviewProxyError("系统代理设置失败：" + err.Error())
		return
	}
	m.setOverviewProxyError("")
}

func (m *Mod) setTunStack(stack string) {
	if m.session.TunResult != nil || m.settings.TunStackOrDefault() == stack {
		return
	}
	if err := m.engine.SetTunOptions(stack, nil); err != nil {
		m.setOverviewProxyError("TUN 栈保存失败：" + err.Error())
	} else {
		m.setOverviewProxyError("")
	}
	m.renderSwitches()
}

func (m *Mod) toggleTun() {
	next := !m.engine.Snapshot().Tun
	if component := m.engine.TunComponentStatus(); component.Supported {
		progress := "正在关闭…"
		if next {
			progress = "正在开启…"
			if !component.Ready {
				progress = "正在安装并开启…"
			}
		}
		m.runTunAction(progress, func() error { return m.engine.SetTunWithInstall(next) })
		return
	}
	if err := m.engine.SetTun(next); err != nil {
		m.setOverviewProxyError(err.Error())
		return
	}
	m.setOverviewProxyError("")
}

func onOff(value bool) string {
	if value {
		return "开启"
	}
	return "关闭"
}

func (m *Mod) renderTakeover(key string, on bool) {
	m.renderSwitch("toggle-"+key, on)
	label, _ := m.document.FindByID(key + "-state")
	label.SetText("已" + onOff(on))
	option, _ := m.document.FindByID(key + "-option")
	if on {
		option.SetAttribute("data-on", "")
	} else {
		option.RemoveAttribute("data-on")
	}
}

func (m *Mod) renderOverviewProxy() {
	if m.currentView != "overview" {
		return
	}
	state := m.store.NodeSnapshot()
	groups := m.engine.SelectorGroups(state)
	selectNode, _ := m.document.FindByID("overview-group")
	selectNode.Clear()
	selected := 0
	if len(groups) == 0 {
		m.overviewSelector = core.CoreProxy{}
		groups = []core.CoreProxy{{Name: "直连模式", Now: "DIRECT", All: []string{"DIRECT"}}}
	} else {
		for i, group := range groups {
			if group.Name == m.overviewGroup {
				selected = i
				break
			}
		}
		m.overviewSelector = groups[selected]
	}
	for _, group := range groups {
		option := m.templates["dialog-option-template"].Clone()
		option.RemoveAttribute("id")
		option.SetAttribute("value", group.Name)
		option.SetText(emoji.Display(core.ProxyLabel(group.Name)))
		selectNode.Append(option)
	}
	selectNode.SetSelectedIndex(selected)
	setDisabled(selectNode, len(groups) == 1)
	m.renderOverviewNodes(groups[selected], state.Nodes)
}

func overviewMembers(names []string, nodes []core.Node) []*core.Node {
	byName := make(map[string]*core.Node, len(nodes))
	for i := range nodes {
		byName[nodes[i].Name] = &nodes[i]
	}
	members := make([]*core.Node, 0, len(names))
	for _, name := range names {
		node, ok := byName[name]
		if !ok {
			// Built-ins and nested groups remain selectable but have no measurements.
			node = &core.Node{Name: name}
		}
		members = append(members, node)
	}
	return members
}

func (m *Mod) renderOverviewNodes(group core.CoreProxy, nodes []core.Node) {
	members := overviewMembers(group.All, nodes)
	groupID := groupSlug(group.Name)
	order := m.groupSortIndex(groupID)
	sortButton, _ := m.document.FindByID("overview-sort")
	sortIcon, _ := m.document.FindByID("overview-sort-icon")
	ping, _ := m.document.FindByID("overview-ping")
	downloadButton, _ := m.document.FindByID("overview-download")
	downloadIcon, _ := m.document.FindByID("overview-download-icon")
	setDisabled(sortButton, len(members) < 2)
	setGroupSortButton(sortButton, sortIcon, order)
	sortLabel, _ := m.document.FindByID("overview-sort-label")
	downloadLabel, _ := m.document.FindByID("overview-download-label")
	m.renderGroupActionLabels(sortLabel, downloadLabel, order, groupID)
	direct, _ := m.document.FindByID("overview-direct")
	direct.SetHidden(m.settings.Mode != core.ModeDirect)
	label, _ := m.document.FindByID("overview-nodes-label")
	selection := "无可用节点"
	if len(members) > 0 {
		selection = group.All[max(0, slices.Index(group.All, group.Now))]
	}
	label.SetText(emoji.Display(core.ProxyLabel(selection)))
	label.SetAttribute("title", core.ProxyLabel(selection))
	canTest := slices.ContainsFunc(members, testableNode)
	m.renderGroupTestButtons(ping, downloadButton, downloadIcon, groupID, canTest)
	m.renderOverviewTestStatus()
	list := m.lists["overview-grid"]
	m.overviewCards = cardGrid{grid: list, selector: group.Name, view: m.overviewCards.view}
	if len(members) == 0 {
		list.Clear()
		list.RemoveAttribute("style")
		list.Append(m.messageRow("无可用节点"))
		return
	}
	m.overviewCards.active = selection
	m.sortGroupNodes(members, order)
	m.overviewCards.nodes = members
	m.renderOverviewCards()
}

func (m *Mod) renderOverviewCards() {
	cards := &m.overviewCards
	selected := cards.active
	for _, node := range cards.visible(m.viewport.Width, true) {
		name := node.Name
		card := m.templates["overview-choice-template"].Clone()
		button, _ := card.FindByID("choice-pick")
		label, _ := card.FindByID("choice-name")
		delay, _ := card.FindByID("choice-delay")
		download, _ := card.FindByID("choice-download")
		displayName := core.ProxyLabel(name)
		label.SetText(emoji.Display(displayName))
		releaseIDs(card, label)
		if node.ID != "" {
			m.renderNodeMetric(cards, delay, node, false)
			m.renderNodeMetric(cards, download, node, true)
		} else {
			delay.Remove()
			download.Remove()
		}
		button.SetAttribute("id", "overview-pick-"+url.PathEscape(name))
		button.SetAttribute("title", displayName)
		button.SetAttribute("aria-label", displayName)
		button.SetAttribute("aria-pressed", strconv.FormatBool(name == selected))
		class := "node-card overview-choice clickable"
		if name == selected {
			class += " active"
		}
		card.SetAttribute("class", class)
		// A single-member rule group can still become the TUN default.
		if len(cards.nodes) == 1 && (m.settings.Mode != core.ModeRule || cards.selector == core.GroupName) {
			button.SetAttribute("disabled", "")
		}
		cards.grid.Append(card)
	}
}

func (m *Mod) pickOverviewNode(name string) {
	group := m.overviewSelector
	if m.currentView == "overview" && slices.Contains(group.All, name) {
		if err := m.engine.SelectGroup(group.Name, name); err != nil {
			m.setOverviewProxyError("切换节点失败：" + err.Error())
		} else {
			m.setOverviewProxyError("")
			m.settings = m.store.SettingsSnapshot()
		}
	}
	m.renderOverviewProxy()
}

func (m *Mod) setOverviewProxyError(message string) {
	if node, ok := m.document.FindByID("overview-proxy-error"); ok {
		node.SetText(emoji.Display(message))
		node.SetHidden(message == "")
	}
}

func (m *Mod) renderModePills() {
	mode := m.store.SettingsSnapshot().Mode
	for _, entry := range []struct {
		mode core.Mode
		id   string
	}{
		{core.ModeRule, "mode-rule"}, {core.ModeGlobal, "mode-global"}, {core.ModeDirect, "mode-direct"},
	} {
		node, ok := m.document.FindByID(entry.id)
		if !ok {
			continue
		}
		class := "pill"
		if entry.mode == mode {
			class = "pill active"
		}
		node.SetAttribute("class", class)
		node.SetAttribute("aria-pressed", strconv.FormatBool(entry.mode == mode))
	}
}
