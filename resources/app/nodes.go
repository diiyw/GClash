package app

import (
	"encoding/base64"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gclash/core"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix/input"
	"github.com/onix-engine/onix/module"
)

// row collects the DOM handles of one cloned list row.
type row struct {
	root  module.HTMLNode
	name  module.HTMLNode
	kind  module.HTMLNode
	delay module.HTMLNode
	pick  module.HTMLNode
}

func (m *Mod) pickNodeByID(group, id string) {
	if m.currentView != "nodes" || m.settings.Mode == core.ModeDirect {
		return
	}
	name := ""
	for _, rendered := range m.nodeGroups {
		if rendered.proxy.Name != group {
			continue
		}
		for _, node := range rendered.nodes {
			if node.ID == id && !unresolvedNode(node) {
				name = node.Name
				break
			}
		}
	}
	p := m.proxyView.ByName[group]
	if name == "" || !p.Selectable() || !slices.Contains(p.All, name) {
		return
	}
	if m.settings.Mode == core.ModeGlobal && group != core.GlobalModeGroup && group != m.proxyView.Global.Now {
		return
	}
	m.pickMember(p, name)
}

func (m *Mod) reportPickedNode(group, name string, proxy core.CoreProxy) {
	if group == core.GlobalModeGroup && m.proxyView.ByName[name].IsGroup() {
		m.expandGroup(name)
		m.reveal = &groupReveal{label: name}
		m.persistUI()
	}
	message := core.ProxyLabel(group) + " 已切换到 " + core.ProxyLabel(name)
	if proxy.Automatic() {
		switch {
		case proxy.Fixed != "":
			message = "已固定 " + core.ProxyLabel(proxy.Fixed)
		case m.settings.GroupSelections[group] == "":
			message = "已取消固定"
		default:
			message = "内核未保留固定节点"
		}
		if proxy.Now != "" {
			message += "，当前使用 " + core.ProxyLabel(proxy.Now)
		}
	}
	m.setStatus(message)
}

func (m *Mod) deleteNodeByID(id string) {
	node, found := m.store.NodeByID(id)
	if !found {
		return
	}
	if err := m.store.DeleteNode(node.ID); err != nil {
		m.setStatus(err.Error())
		return
	}
	if err := m.engine.Apply(); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.setStatus("已删除 " + node.Name)
}

// nodeRowHandle retains a card's bounds and stable id for context-menu actions.
type nodeRowHandle struct {
	root module.HTMLNode
	id   string
}

type renderedNodeGroup struct {
	pane module.HTMLNode
	cardGrid
	rows []nodeRowHandle
}

func (m *Mod) nodeRowAt(content *module.Content, x, y float32) string {
	y, ok := nodeScrollPointY(content, "node-groups", x, y)
	if !ok {
		return ""
	}
	for scrollID, group := range m.nodeGroups {
		if len(group.rows) == 0 {
			continue
		}
		rowY, ok := nodeScrollPointY(content, scrollID, x, y)
		if !ok {
			continue
		}
		for _, row := range group.rows {
			rect, ok := row.root.Bounds()
			if ok && x >= rect.X && x < rect.X+rect.Width && rowY >= rect.Y && rowY < rect.Y+rect.Height {
				m.nodeMenuGroup = group.proxy.Name
				return row.id
			}
		}
	}
	return ""
}

// Onix reports unscrolled layout bounds. Clip the hit to each viewport
// before converting it to the coordinates of the contents.
func nodeScrollPointY(content *module.Content, id string, x, y float32) (float32, bool) {
	pane, ok := content.HTMLNode(content.Root(), id)
	if !ok {
		return 0, false
	}
	rect, ok := pane.Bounds()
	if !ok || x < rect.X || x >= rect.X+rect.Width || y < rect.Y || y >= rect.Y+rect.Height {
		return 0, false
	}
	if area, ok := pane.ScrollContainer(); ok {
		offset, _ := content.ScrollOffset(area)
		y += offset.Y()
	}
	return y, true
}

func (m *Mod) openNodeMenu(id string, x, y float32) {
	m.nodeMenuID = id
	menu, ok := m.document.FindByID("node-menu")
	if !ok {
		return
	}
	m.positionContextMenu(menu, x, y, 72)
	if button, ok := m.document.FindByID("node-menu-test"); ok {
		label := "测试 Ping"
		if m.downloadMode {
			label = "测试下载速度"
		}
		button.SetText(label)
	}
	menu.SetHidden(false)
}

func (m *Mod) closeNodeMenu() {
	m.nodeMenuID, m.nodeMenuGroup = "", ""
	if menu, ok := m.document.FindByID("node-menu"); ok {
		menu.SetHidden(true)
	}
}

func (m *Mod) deleteNodeFromMenu() {
	id := m.nodeMenuID
	m.closeNodeMenu()
	m.deleteNodeByID(id)
}

// pollNodePointer opens the node menu on right-click and dismisses it on an
// outside click or Escape. Menu clicks are left for their normal DOM event.
func (m *Mod) pollNodePointer(c *module.Context) {
	if m.currentView != "nodes" {
		m.closeNodeMenu()
		return
	}
	in, ok := c.Content().Resource[*input.State]()
	if !ok || in == nil {
		return
	}
	if m.groupTools.name != "" {
		if in.KeyPressed(input.KeyEscape) {
			m.closeGroupTools()
		}
		return
	}
	if m.nodeImportOpen {
		if in.KeyPressed(input.KeyEscape) {
			m.setNodeImportOpen(false)
		}
		return
	}
	pointer := in.Pointer()
	if in.MousePressed(input.MouseRight) {
		if id := m.nodeRowAt(c.Content(), pointer.X, pointer.Y); id != "" {
			m.openNodeMenu(id, pointer.X, pointer.Y)
		} else {
			m.closeNodeMenu()
		}
		return
	}
	if in.MousePressed(input.MouseLeft) && m.nodeMenuID != "" {
		menu, menuOK := m.document.FindByID("node-menu")
		if menuOK {
			if rect, valid := menu.Bounds(); valid &&
				pointer.X >= rect.X && pointer.X < rect.X+rect.Width &&
				pointer.Y >= rect.Y && pointer.Y < rect.Y+rect.Height {
				return
			}
		}
		m.closeNodeMenu()
	}
	if in.KeyPressed(input.KeyEscape) {
		m.closeNodeMenu()
	}
}

const nodeImportHint = "支持 SS、Trojan、SOCKS5 和 HTTP(S) 分享链接"

func (m *Mod) setNodeImportOpen(open bool) {
	m.nodeImportOpen = open
	if open {
		m.closeNodeMenu()
		m.setNodeImportStatus(nodeImportHint)
	}
	if dialog, ok := m.document.FindByID("node-import-dialog"); ok {
		dialog.SetHidden(!open)
	}
}

func (m *Mod) setNodeImportStatus(text string) {
	if node, ok := m.document.FindByID("node-import-status"); ok {
		node.SetText(emoji.Display(text))
	}
}

// clearNodeDraft empties the import textarea.
func (m *Mod) clearNodeDraft() {
	m.draftNodes = ""
	m.resetInput("node-input-slot", "node-input", "粘贴分享链接，每行一条")
}

func (m *Mod) importNodes() {
	links := strings.Split(m.draftNodes, "\n")
	nodes := make([]core.Node, 0, len(links))
	failures := 0
	for _, link := range links {
		link = strings.TrimSpace(link)
		if link == "" {
			continue
		}
		node, err := core.ParseLink(link)
		if err != nil {
			failures++
			continue
		}
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 {
		m.setNodeImportStatus("没有可导入的分享链接")
		return
	}
	if err := m.store.Update(func(state *core.State) error {
		state.Nodes = append(state.Nodes, nodes...)
		return nil
	}); err != nil {
		m.setNodeImportStatus("导入失败：" + err.Error())
		return
	}
	m.clearNodeDraft()
	if err := m.engine.Apply(); err != nil {
		message := "节点已保存，应用失败：" + err.Error()
		m.setNodeImportStatus(message)
		m.setStatus(message)
		return
	}
	message := fmt.Sprintf("已导入 %d 个节点", len(nodes))
	if failures > 0 {
		message += fmt.Sprintf("，%d 行无法解析", failures)
	}
	m.setStatus(message)
	m.setNodeImportOpen(false)
}

type nodeGroup struct {
	Label                string
	Proxy                core.CoreProxy
	Nodes                []*core.Node
	canTest, canDownload bool
}

// Keep the controller's membership order. Group cards and built-ins are
// references, not imported nodes, so they never get deletion actions.
func displayMember(name string, group core.CoreProxy, occurrence int, view core.ProxyView, nodes map[string]*core.Node) *core.Node {
	if node := nodes[name]; node != nil {
		return node
	}
	p, ok := view.ByName[name]
	if p.IsGroup() || len(p.All) > 0 {
		label := "分组"
		if p.Now != "" {
			label += " · " + core.ProxyLabel(p.Now)
		}
		return &core.Node{ID: "group:" + name, Name: name, Type: label}
	}
	if core.BuiltinProxy(name) {
		return &core.Node{ID: "builtin:" + name, Name: name, Type: name}
	}
	if record, found := group.ProviderMember(name, occurrence); found {
		id := "provider:" + base64.RawURLEncoding.EncodeToString([]byte(record.Provider)) + ":" + name
		node := &core.Node{ID: id, Name: name, Type: record.Type, Provider: record.Provider}
		if n := len(record.History); n > 0 {
			node.Delay = record.History[n-1].Delay
			if node.Delay == 0 || node.Delay > 100000 {
				node.Delay = core.DelayError
			}
		}
		return node
	}
	if !ok {
		return &core.Node{ID: "unresolved:" + name, Name: name, Type: "待加载"}
	}
	return &core.Node{ID: "provider:" + name, Name: name, Type: p.Type}
}

func displayMembers(group core.CoreProxy, view core.ProxyView, nodes map[string]*core.Node) []*core.Node {
	out := make([]*core.Node, 0, len(group.All))
	seen := make(map[string]int)
	for _, member := range group.All {
		out = append(out, displayMember(member, group, seen[member], view, nodes))
		if len(group.ProviderMembers[member]) > 1 {
			seen[member]++
		}
	}
	return out
}

func unresolvedNode(node *core.Node) bool { return strings.HasPrefix(node.ID, "unresolved:") }

// An inactive subscription may have a static node with the same name as a
// live provider member. Only active static nodes can supply card identities.
func enabledNodesByName(state core.State) map[string]*core.Node {
	enabled := make(map[string]bool, len(state.Subscriptions)+1)
	enabled[""] = true
	for _, sub := range state.Subscriptions {
		enabled[sub.ID] = sub.Enabled
	}
	byName := make(map[string]*core.Node, len(state.Nodes))
	for i := range state.Nodes {
		node := &state.Nodes[i]
		if enabled[node.SubID] {
			byName[node.Name] = node
		}
	}
	return byName
}

func groupNodes(state core.State, view core.ProxyView) []nodeGroup {
	if view.Mode == core.ModeDirect {
		return nil
	}
	byName := enabledNodesByName(state)
	var groups []nodeGroup
	add := func(proxy core.CoreProxy) {
		if proxy.Name == "" {
			return
		}
		group := nodeGroup{Label: proxy.Name, Proxy: proxy, Nodes: displayMembers(proxy, view, byName)}
		groups = append(groups, group)
	}
	if view.Mode == core.ModeGlobal {
		add(view.Global)
		if child := view.ByName[view.Global.Now]; child.IsGroup() && child.Name != core.GlobalModeGroup && slices.Contains(view.Global.All, child.Name) {
			add(child)
		}
		return groups
	}
	mentioned := make(map[string]bool, len(state.Nodes))
	// The generated default selector must not obscure a profile whose only
	// group is GLOBAL. Leave unrelated manual imports in their own section.
	onlyDefault := len(view.Groups) == 1 && view.Groups[0].Name == core.GroupName
	if len(view.Groups) == 0 || onlyDefault && (view.ConfiguredGlobal || state.MatchTarget == core.GlobalModeGroup) {
		for _, name := range view.Global.All {
			mentioned[name] = true
		}
		if !view.Global.Hidden {
			add(view.Global)
		}
	}
	for _, proxy := range view.Groups {
		if proxy.Name == core.GroupName {
			continue
		}
		for _, member := range proxy.All {
			mentioned[member] = true
		}
		if !proxy.Hidden {
			add(proxy)
		}
	}
	// Manual imports and nodes not covered by any subscription group are
	// managed here. Do not re-expose nodes owned only by hidden groups.
	var rest []*core.Node
	for i := range state.Nodes {
		node := &state.Nodes[i]
		if byName[node.Name] != nil && !mentioned[node.Name] {
			rest = append(rest, node)
		}
	}
	if len(rest) > 0 {
		label := "未分组"
		if _, exists := view.ByName[label]; exists {
			label = core.GroupName
		}
		groups = append(groups, nodeGroup{Label: label, Proxy: view.ByName[core.GroupName], Nodes: rest})
	}
	return groups
}

func (m *Mod) displayedGroups() []nodeGroup {
	state := m.store.NodeSnapshot()
	return groupNodes(state, m.readGroups(state))
}

func (m *Mod) renderNodeList() {
	if m.currentView != "nodes" {
		return
	}
	list, ok := m.lists["node-list"]
	if !ok {
		return
	}
	container, hasGroups := m.lists["node-groups"]
	if !hasGroups {
		return
	}
	state := m.store.NodeSnapshot()
	view := m.readGroups(state)
	groups := groupNodes(state, view)
	if m.nodeGroups == nil || m.nodeScroll.mode != view.Mode || m.nodeScroll.search != (m.searchFolds != nil) {
		m.nodeScroll.mode, m.nodeScroll.search = view.Mode, m.searchFolds != nil
		m.nodeScroll.restore = 2 // Wait one layout before applying saved offsets.
	}
	list.Clear()
	container.Clear()
	previousGroups := m.nodeGroups
	m.nodeGroups = nil
	container.SetHidden(len(groups) == 0)
	if test, ok := m.document.FindByID("node-test"); ok {
		setDisabled(test, len(groups) == 0 && !m.testing)
	}
	if len(groups) == 0 {
		m.renderGroupToggle(nil)
		// The empty state spans the page outside the grouped cards.
		list.SetHidden(false)
		message := "还没有节点，先导入分享链接或添加订阅"
		if view.Mode == core.ModeDirect {
			message = "直连模式下无需选择节点，切到规则或全局模式后可选择。"
		} else if len(state.Nodes) > 0 {
			message = "没有可见的分组或可用节点"
		}
		list.Append(m.messageRow(message))
		return
	}
	list.SetHidden(true)
	if button, ok := m.document.FindByID("node-hide-unavailable"); ok {
		if m.hideUnavailable {
			button.SetText("显示不可用")
		} else {
			button.SetText("隐藏不可用")
		}
	}
	m.renderGroupToggle(groups)
	m.nodeGroups = make(map[string]*renderedNodeGroup, len(groups))
	query := strings.TrimSpace(m.nodeQuery)
	global, _ := nodeFilter{Query: query}.compile(view, true)
	for index, group := range groups {
		m.applyDelays(group.Proxy.Name, group.Nodes)
		// Group tests include all members even when the search has no hits.
		group.canTest = slices.ContainsFunc(group.Nodes, func(n *core.Node) bool { return canMeasure(n, false, false) })
		group.canDownload = slices.ContainsFunc(group.Nodes, testableNode)
		order := m.groupSortIndex(groupSlug(group.Label))
		m.filterMembers(&group, global)
		m.sortGroupNodes(group.Proxy.Name, group.Nodes, order)
		if query != "" && len(group.Nodes) == 0 {
			continue
		}
		scrollID := "group-scroll-" + groupSlug(group.Label) + "-" + strconv.Itoa(index)
		container.Append(m.groupSection(group, order, scrollID, previousGroups[scrollID]))
	}
	if len(m.nodeGroups) == 0 {
		container.Append(m.messageRow("没有匹配的节点或分组"))
	}
}

func (m *Mod) sortGroupNodes(group string, nodes []*core.Node, order int) {
	switch nodeSortOptions[order].value {
	case "name":
		sort.SliceStable(nodes, func(i, j int) bool { return strings.ToLower(nodes[i].Name) < strings.ToLower(nodes[j].Name) })
	case "latency":
		download := m.downloadMode && m.currentView == "nodes"
		rank := func(node *core.Node) int64 {
			if download {
				if node.DownloadRate <= 0 {
					return 0
				}
				return -node.DownloadRate
			}
			switch {
			case m.measuring(group, node, false):
				return 100003
			case node.Delay > 0:
				return int64(node.Delay)
			case node.Delay == core.DelayTimeout:
				return 100001
			case node.Delay == core.DelayError:
				return 100002
			default:
				return 100004
			}
		}
		sort.SliceStable(nodes, func(i, j int) bool { return rank(nodes[i]) < rank(nodes[j]) })
	}
}

var nodeSortOptions = [...]struct{ value, label, icon string }{
	{"", "默认排序", "icons/group-sort-default.svg"},
	{"latency", "按测速结果排序", "icons/group-sort-result.svg"},
	{"name", "按名称排序", "icons/group-sort-name.svg"},
}

func (m *Mod) groupSortIndex(groupID string) int {
	value, ok := m.groupSort[groupID]
	if !ok {
		value = m.nodeSort // Preserve the previous global preference as the default.
	}
	for index, option := range nodeSortOptions {
		if value == option.value {
			return index
		}
	}
	return 0
}

func (m *Mod) cycleGroupSort(groupID string) {
	for _, group := range m.displayedGroups() {
		if groupSlug(group.Label) == groupID {
			m.expandGroup(group.Label)
			next := (m.groupSortIndex(groupID) + 1) % len(nodeSortOptions)
			m.groupSort[groupID] = nodeSortOptions[next].value
			m.persistUI()
			return
		}
	}
}

func setGroupSortButton(button, icon module.HTMLNode, order int) {
	option := nodeSortOptions[order]
	label := option.label + "，点击切换排序"
	button.SetAttribute("aria-label", label)
	button.SetAttribute("title", label)
	icon.SetAttribute("src", option.icon)
}

func testableNode(node *core.Node) bool {
	return node.ID != "" && !unresolvedNode(node) && !strings.HasPrefix(node.ID, "builtin:") && !strings.HasPrefix(node.ID, "group:") && !strings.HasPrefix(node.ID, "provider:")
}

func (m *Mod) renderGroupActionLabels(sortLabel, downloadLabel module.HTMLNode, order int, groupID string) {
	sortLabel.SetText(nodeSortOptions[order].label)
	if m.testingDownload && m.testGroupID == groupID {
		downloadLabel.SetText("停止")
	} else {
		downloadLabel.SetText("测下载")
	}
}

func (m *Mod) renderGroupTestButtons(ping, download, icon module.HTMLNode, groupID string, canTest, canDownload bool) {
	stop := m.testingDownload && m.testGroupID == groupID
	setDisabled(ping, !canTest || m.testing)
	setDisabled(download, !stop && (!canDownload || m.testing))
	label, src := "测试下载速度", "icons/group-download.svg"
	if stop {
		label, src = "停止下载测速", "icons/group-stop.svg"
	}
	download.SetAttribute("aria-label", label)
	download.SetAttribute("title", label)
	icon.SetAttribute("src", src)
}

// groupSection renders one collapsible group: a header button and the grid of
// its cards. A collapsed group keeps its header so it can be reopened.
func (m *Mod) groupSection(group nodeGroup, order int, scrollID string, rendered *renderedNodeGroup) module.HTMLNode {
	section := m.templates["group-template"].Clone()
	section.RemoveAttribute("id")
	kind := "node-group"
	collapsed := m.groupCollapsed(group)
	if collapsed {
		kind = "node-group collapsed"
	}
	section.SetAttribute("class", kind)
	bar, _ := section.FindByID("group-head")
	head, _ := section.FindByID("group-toggle")
	caret, _ := section.FindByID("group-caret")
	name, _ := section.FindByID("group-name")
	count, _ := section.FindByID("group-count")
	pane, _ := section.FindByID("group-scroll")
	grid, _ := section.FindByID("group-grid")
	sortButton, _ := section.FindByID("group-sort")
	sortIcon, _ := section.FindByID("group-sort-icon")
	ping, _ := section.FindByID("group-ping")
	download, _ := section.FindByID("group-download")
	downloadIcon, _ := section.FindByID("group-download-icon")
	groupID := groupSlug(group.Label)
	bar.SetAttribute("id", "group-head-"+groupID)
	options, _ := section.FindByID("group-options")
	options.SetAttribute("id", "group-options-"+groupID)
	m.setGroupToolsButton(options, group)
	sortButton.SetAttribute("id", "group-sort-"+groupID)
	setGroupSortButton(sortButton, sortIcon, order)
	ping.SetAttribute("id", "group-ping-"+groupID)
	download.SetAttribute("id", "group-download-"+groupID)
	setDisabled(sortButton, len(group.Nodes) < 2)
	m.renderGroupTestButtons(ping, download, downloadIcon, groupID, group.canTest, group.canDownload)
	sortLabel, _ := section.FindByID("group-sort-label")
	downloadLabel, _ := section.FindByID("group-download-label")
	m.renderGroupActionLabels(sortLabel, downloadLabel, order, groupID)
	releaseIDs(sortLabel, downloadLabel)
	head.SetAttribute("id", "group-toggle-"+groupID)
	if rendered != nil && rendered.pane.Remove() {
		// Keep the existing scroll container when only its cards need repainting.
		pane.Remove()
		section.Append(rendered.pane)
		pane, grid = rendered.pane, rendered.grid
	} else {
		pane.SetAttribute("id", scrollID)
		releaseIDs(grid)
		// The first layout establishes which other groups are in view.
		rendered = &renderedNodeGroup{pane: pane, cardGrid: cardGrid{grid: grid, offscreen: len(m.nodeGroups) > 0}}
	}
	setDisabled(head, group.Proxy.Name == core.GlobalModeGroup)
	head.SetAttribute("aria-controls", scrollID)
	head.SetAttribute("aria-expanded", strconv.FormatBool(!collapsed))
	label := core.ProxyLabel(group.Label)
	head.SetAttribute("aria-label", label)
	head.SetAttribute("title", "展开或折叠 "+label)
	caretIcon := "icons/caret-down.svg"
	if collapsed {
		caretIcon = "icons/caret-right.svg"
	}
	caret.SetAttribute("src", caretIcon)
	name.SetText(emoji.Display(label))
	count.SetText(strconv.Itoa(len(group.Nodes)) + " 个")
	current, _ := section.FindByID("group-current")
	current.SetAttribute("id", "group-current-"+groupID)
	if selected := group.Proxy.Now; selected != "" && slices.Contains(group.Proxy.All, selected) {
		current.SetText(emoji.Display("已选 " + core.ProxyLabel(selected)))
		hint := "定位当前节点 " + m.memberLabel(selected)
		current.SetAttribute("title", hint)
		current.SetAttribute("aria-label", hint)
		current.SetAttribute("aria-controls", scrollID)
		setDisabled(current, !slices.ContainsFunc(group.Nodes, func(node *core.Node) bool { return node.Name == selected }))
	} else {
		current.SetHidden(true)
	}
	rendered.proxy = group.Proxy
	rendered.nodes = group.Nodes
	if collapsed {
		rendered.nodes = nil
	}
	m.renderGroupCards(rendered)
	if !collapsed && len(group.Nodes) == 0 {
		message := "暂无可用成员"
		if len(group.Proxy.All) > 0 {
			message = "没有符合筛选条件的节点"
		}
		grid.Append(m.messageRow(message))
	}
	pane.SetHidden(collapsed)
	m.nodeGroups[scrollID] = rendered
	// head keeps its generated id: it is the click target. The remaining nodes
	// must drop the template ids, or FindByID becomes ambiguous.
	releaseIDs(caret, name, count, sortIcon, downloadIcon)
	return section
}

func (m *Mod) locateCurrent(slug string) {
	if m.currentView != "nodes" {
		return
	}
	for _, group := range m.displayedGroups() {
		if groupSlug(group.Label) != slug || group.Proxy.Now == "" {
			continue
		}
		if m.groupCollapsed(group) {
			m.expandGroup(group.Label)
			m.persistUI()
			m.renderNodeList()
		}
		m.reveal = &groupReveal{label: group.Label, memberOf: group.Proxy.Name}
		return
	}
}

// groupSlug keeps labels readable in DOM IDs and disambiguates labels that
// would otherwise collide after stripping punctuation or emoji.
func groupSlug(label string) string {
	var builder strings.Builder
	dash := false
	for _, r := range label {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			builder.WriteRune(r)
			dash = false
		case !dash:
			builder.WriteRune('-')
			dash = true
		}
	}
	slug := strings.Trim(builder.String(), "-")
	if slug == "" {
		slug = "group"
	}
	if slug != label {
		return slug + ":" + base64.RawURLEncoding.EncodeToString([]byte(label))
	}
	return slug
}

// Subscription groups start folded. The flat GLOBAL list is always open,
// and the local ungrouped bucket stays usable on a fresh installation.
func (m *Mod) groupCollapsed(group nodeGroup) bool {
	if group.Proxy.Name == core.GlobalModeGroup {
		return false
	}
	if m.searchFolds != nil {
		return m.searchFolds[group.Label]
	}
	if collapsed, saved := m.collapsed[group.Label]; saved {
		return collapsed
	}
	return group.Proxy.Name != core.GroupName
}

func (m *Mod) expandGroup(label string) {
	delete(m.searchFolds, label)
	m.collapsed[label] = false
}

func (m *Mod) setGroupFold(label string, folded bool) {
	if m.searchFolds != nil {
		m.searchFolds[label] = folded
	} else {
		m.collapsed[label] = folded
	}
}

// toggleGroup folds or unfolds one group.
func (m *Mod) toggleGroup(slug string) {
	for _, group := range m.displayedGroups() {
		if groupSlug(group.Label) != slug || group.Proxy.Name == core.GlobalModeGroup {
			continue
		}
		m.setGroupFold(group.Label, !m.groupCollapsed(group))
		m.renderNodeList()
		m.persistUI()
		return
	}
}

func (m *Mod) hasCollapsedGroup(groups []nodeGroup) bool {
	return slices.ContainsFunc(groups, m.groupCollapsed)
}

func (m *Mod) renderGroupToggle(groups []nodeGroup) {
	button, _ := m.document.FindByID("node-toggle-all")
	if len(groups) == 0 || len(groups) == 1 && groups[0].Proxy.Name == core.GlobalModeGroup {
		button.SetAttribute("disabled", "")
	} else {
		button.RemoveAttribute("disabled")
	}
	label, icon := "全部折叠", "icons/node-collapse-all.svg"
	if m.hasCollapsedGroup(groups) {
		label, icon = "全部展开", "icons/node-expand-all.svg"
	}
	button.SetAttribute("aria-label", label)
	image, _ := button.FindByID("node-toggle-all-icon")
	image.SetAttribute("src", icon)
	hint, _ := m.document.FindByID("node-toggle-all-hint")
	hint.SetText(label)
}

func (m *Mod) toggleAllGroups() {
	groups := m.displayedGroups()
	if len(groups) == 0 {
		return
	}
	fold := !m.hasCollapsedGroup(groups)
	for _, group := range groups {
		if group.Proxy.Name != core.GlobalModeGroup {
			m.setGroupFold(group.Label, fold)
		}
	}
	m.renderNodeList()
	m.persistUI()
}

func (m *Mod) nodeRow(node *core.Node, group *renderedNodeGroup) row {
	item := row{root: m.templates["row-template"].Clone()}
	item.pick, _ = item.root.FindByID("row-pick")
	item.name, _ = item.root.FindByID("row-name")
	item.kind, _ = item.root.FindByID("row-type")
	item.delay, _ = item.root.FindByID("row-delay")
	item.name.SetText(emoji.Display(node.Name))
	protocol := strings.ToUpper(strings.TrimSpace(node.Type))
	if strings.HasPrefix(node.ID, "group:") {
		protocol = emoji.Display(node.Type)
	}
	item.kind.SetHidden(m.groupOptions[group.proxy.Name].HideType)
	item.kind.SetText(protocol)
	item.kind.SetAttribute("data-protocol", protocol)
	releaseIDs(item.name, item.kind)
	m.renderNodeMetric(&group.cardGrid, item.delay, node, m.downloadMode)
	item.root.RemoveAttribute("id")
	key := strings.ReplaceAll(strings.ReplaceAll(group.proxy.Name, "%", "%25"), "|", "%7C")
	item.pick.SetAttribute("id", "pick-"+key+"|"+node.ID)
	renderChoice(item.root, item.pick, group.proxy, node, "node-card")
	return item
}
