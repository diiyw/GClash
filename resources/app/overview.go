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
	m.overviewLevel = ""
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
	label.SetText(m.tr("已" + onOff(on)))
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
	view := m.readGroups(state)
	var usage core.RuleUsage
	if view.Mode == core.ModeRule {
		usage = m.overviewUsage()
	}
	groups, selected := view.OverviewEntries(usage, m.overviewGroup)
	selectNode, _ := m.document.FindByID("overview-group")
	selectNode.Clear()
	if view.Mode == core.ModeDirect {
		groups = []core.CoreProxy{{Name: "直连模式", Type: "Direct", Now: "DIRECT", All: []string{"DIRECT"}}}
	} else if len(groups) == 0 {
		groups = []core.CoreProxy{{Name: "无可用分组", Type: "Empty"}}
	}
	for _, group := range groups {
		option := m.templates["dialog-option-template"].Clone()
		option.RemoveAttribute("id")
		option.SetAttribute("value", group.Name)
		label := core.ProxyLabel(group.Name)
		if count := usage.Counts[group.Name]; count > 0 {
			if group.Name == usage.Match {
				label += " · MATCH"
			} else {
				label += " · " + strconv.Itoa(count) + " 条规则"
			}
		}
		option.SetText(emoji.Display(label))
		option.SetAttribute("title", m.memberLabel(group.Name))
		selectNode.Append(option)
	}
	selectNode.SetSelectedIndex(selected)
	setDisabled(selectNode, len(groups) == 1)
	root := groups[selected]
	m.overviewPath = view.Path(root)
	nodes := enabledNodesByName(state)
	m.scheduleAutoDelay(nodes)
	m.renderOverviewNodes(m.renderOverviewPath(root), nodes)
}

// Show the leaf by default, with one control per ancestor. A hidden automatic
// group can be reached here without exposing it as an independent rule entry.
func (m *Mod) renderOverviewPath(root core.CoreProxy) core.CoreProxy {
	bar, _ := m.document.FindByID("overview-path")
	bar.Clear()
	path := m.overviewPath
	bar.SetHidden(len(path) < 2)
	if len(path) < 2 {
		m.overviewLevel = ""
		return root
	}
	current := slices.IndexFunc(path, func(p core.CoreProxy) bool { return p.Name == m.overviewLevel })
	if current < 0 {
		m.overviewLevel = ""
		current = len(path) - 1
	}
	for i, level := range path {
		button := m.templates["overview-level-template"].Clone()
		button.SetAttribute("id", "overview-level-"+strconv.Itoa(i))
		button.SetAttribute("aria-pressed", strconv.FormatBool(i == current))
		if i == current {
			button.SetAttribute("class", "pill active")
		}
		label := core.ProxyLabel(level.Name)
		if i > 0 {
			label = "→ " + label
		}
		button.SetText(emoji.Display(label))
		button.SetAttribute("title", m.memberLabel(level.Name))
		bar.Append(button)
	}
	return path[current]
}

func (m *Mod) renderOverviewNodes(group core.CoreProxy, nodes map[string]*core.Node) {
	members := displayMembers(group, m.proxyView, nodes)
	m.applyDelays(group.Name, members)
	groupID := groupSlug(group.Name)
	order := m.overviewSort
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
		switch {
		case slices.Contains(group.All, group.Now):
			selection = group.Now
		case group.Automatic():
			selection = "自动选择"
		default:
			selection = "等待内核选择"
		}
	}
	heading := m.memberLabel(selection)
	label.SetText(emoji.Display(heading))
	label.SetAttribute("title", heading)
	canTest := slices.ContainsFunc(members, func(n *core.Node) bool { return canMeasure(n, false, true) })
	m.renderGroupTestButtons(ping, downloadButton, downloadIcon, groupID, canTest, slices.ContainsFunc(members, testableNode))
	list := m.lists["overview-grid"]
	m.overviewCards = cardGrid{grid: list, proxy: group, view: m.overviewCards.view}
	m.renderOverviewTestStatus()
	if len(members) == 0 {
		list.Clear()
		list.RemoveAttribute("style")
		list.Append(m.messageRow("无可用节点"))
		return
	}
	m.sortGroupNodes(group.Name, members, order)
	m.overviewCards.nodes = members
	m.renderOverviewCards()
}

func (m *Mod) renderOverviewCards() {
	cards := &m.overviewCards
	for _, node := range cards.visible(m.viewport.Width, true) {
		name := node.Name
		card := m.templates["overview-choice-template"].Clone()
		button, _ := card.FindByID("choice-pick")
		label, _ := card.FindByID("choice-name")
		delay, _ := card.FindByID("choice-delay")
		download, _ := card.FindByID("choice-download")
		displayName := m.memberLabel(name)
		label.SetText(emoji.Display(displayName))
		releaseIDs(card, label)
		if canMeasure(node, false, true) {
			m.renderNodeMetric(cards, delay, node, false)
		} else {
			delay.Remove()
		}
		if testableNode(node) {
			m.renderNodeMetric(cards, download, node, true)
		} else {
			download.Remove()
		}
		key := url.PathEscape(name)
		if node.Provider != "" {
			key += "|" + url.PathEscape(node.ID)
		}
		button.SetAttribute("id", "overview-pick-"+key)
		renderChoice(card, button, cards.proxy, node, "node-card overview-choice")
		cards.grid.Append(card)
	}
}

func (m *Mod) pickOverviewNode(name, id string) {
	group := m.overviewCards.proxy
	if m.currentView == "overview" && m.settings.Mode != core.ModeDirect && slices.ContainsFunc(m.overviewCards.nodes, func(n *core.Node) bool {
		return n.Name == name && (id == "" || n.ID == id) && !unresolvedNode(n)
	}) {
		m.pickMember(group, name)
	}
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
