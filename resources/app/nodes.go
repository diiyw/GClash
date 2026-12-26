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
	name := ""
	if strings.HasPrefix(id, "builtin:") {
		// Built-ins such as DIRECT are not store nodes; the id carries the
		// proxy name itself.
		if candidate := strings.TrimPrefix(id, "builtin:"); core.BuiltinProxy(candidate) {
			name = candidate
		}
	}
	if node, ok := m.store.NodeByID(id); ok {
		name = node.Name
	}
	if name == "" {
		return
	}
	if err := m.engine.SelectGroup(group, name); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.settings = m.store.SettingsSnapshot()
	if m.settings.Mode == core.ModeRule && m.engine.Snapshot().Tun {
		m.overviewGroup = m.settings.TunGroup
		m.persistUI()
	}
	m.setStatus(core.ProxyLabel(group) + " 已切换到 " + core.ProxyLabel(name))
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
	m.nodeMenuID = ""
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
	Label    string
	Selector string
	Nodes    []*core.Node
}

// groupNodes buckets the nodes the way the subscription itself organises them:
// one group per proxy-group the subscription shipped, in its own order, with the
// members in the order the group lists them. A node can legitimately appear in
// several groups, because a provider usually puts every node into each selector.
// Anything the groups do not mention, plus every manual import, lands in a
// trailing 「未分组」 bucket. In global mode, the GLOBAL selector also
// appears so its outbound can be changed on this page.
func (m *Mod) groupNodes(state core.State) []nodeGroup {
	enabledSubs := make(map[string]bool, len(state.Subscriptions))
	for _, sub := range state.Subscriptions {
		enabledSubs[sub.ID] = sub.Enabled
	}
	// Each group owns its member order. All groups share the immutable
	// nodes in this display snapshot, even when every selector lists them.
	byName := make(map[string]*core.Node, len(state.Nodes))
	for i := range state.Nodes {
		node := &state.Nodes[i]
		if node.SubID != "" && !enabledSubs[node.SubID] {
			continue
		}
		byName[node.Name] = node
	}
	groups := make([]nodeGroup, 0, len(state.Subscriptions)+1)
	mentioned := make(map[string]bool, len(state.Nodes))
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for _, group := range sub.Groups {
			nodes := make([]*core.Node, 0, len(group.Proxies))
			for _, member := range group.Proxies {
				node, ok := byName[member]
				if !ok {
					// A reference to another group stays hidden, but mihomo
					// built-ins such as DIRECT are selectable members, so they
					// get a synthetic card of their own.
					if core.BuiltinProxy(member) {
						nodes = append(nodes, &core.Node{
							ID:   "builtin:" + member,
							Name: member,
							Type: member,
						})
						mentioned[member] = true
					}
					continue
				}
				nodes = append(nodes, node)
				mentioned[node.Name] = true
			}
			if len(nodes) == 0 {
				continue
			}
			groups = append(groups, nodeGroup{Label: group.Name, Selector: group.Name, Nodes: nodes})
		}
	}
	// The core selector GClash builds follows proxy-group order, so nodes keep a
	// stable meaning wherever they are shown.
	var rest []*core.Node
	for i := range state.Nodes {
		node := &state.Nodes[i]
		if node.SubID != "" && !enabledSubs[node.SubID] {
			continue
		}
		if !mentioned[node.Name] {
			rest = append(rest, node)
		}
	}
	if len(rest) > 0 {
		groups = append(groups, nodeGroup{Label: "未分组", Selector: core.GroupName, Nodes: rest})
	}
	if state.Settings.Mode == core.ModeGlobal && len(groups) > 0 {
		for _, group := range groups {
			if group.Selector == core.GlobalModeGroup {
				return groups
			}
		}
		seen := make(map[string]bool, len(state.Nodes))
		var nodes []*core.Node
		for _, group := range groups {
			for _, node := range group.Nodes {
				if !seen[node.Name] {
					seen[node.Name] = true
					nodes = append(nodes, node)
				}
			}
		}
		groups = append(groups, nodeGroup{Label: core.GlobalModeGroup, Selector: core.GlobalModeGroup, Nodes: nodes})
	}
	return groups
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
	active := m.activeGroups(state.Settings)
	list.Clear()
	container.Clear()
	previousGroups := m.nodeGroups
	m.nodeGroups = nil
	container.SetHidden(len(state.Nodes) == 0)
	if len(state.Nodes) == 0 {
		m.renderGroupToggle(nil)
		// The empty state spans the page outside the grouped cards.
		list.SetHidden(false)
		list.Append(m.messageRow("还没有节点，先导入分享链接或添加订阅"))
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
	groups := m.groupNodes(state)
	m.renderGroupToggle(groups)
	m.nodeGroups = make(map[string]*renderedNodeGroup, len(groups))
	query := strings.ToLower(strings.TrimSpace(m.nodeQuery))
	for index, group := range groups {
		order := m.groupSortIndex(groupSlug(group.Label))
		if m.hideUnavailable {
			available := group.Nodes[:0]
			for _, node := range group.Nodes {
				if m.nodeTestValue(node) >= 0 {
					available = append(available, node)
				}
			}
			group.Nodes = available
		}
		m.sortGroupNodes(group.Nodes, order)
		if query != "" && !strings.Contains(strings.ToLower(group.Label), query) && !strings.Contains(strings.ToLower(core.ProxyLabel(group.Selector)), query) {
			matches := group.Nodes[:0]
			for _, node := range group.Nodes {
				if strings.Contains(strings.ToLower(node.Name+" "+node.Type), query) {
					matches = append(matches, node)
				}
			}
			group.Nodes = matches
		}
		if query != "" && len(group.Nodes) == 0 {
			continue
		}
		scrollID := "group-scroll-" + groupSlug(group.Label) + "-" + strconv.Itoa(index)
		container.Append(m.groupSection(group, active, order, scrollID, previousGroups[scrollID]))
	}
	if len(m.nodeGroups) == 0 {
		container.Append(m.messageRow("没有匹配的节点或分组"))
	}
}

func (m *Mod) sortGroupNodes(nodes []*core.Node, order int) {
	if order != 0 {
		sort.SliceStable(nodes, func(i, j int) bool {
			if nodeSortOptions[order].value == "name" {
				return nodes[i].Name < nodes[j].Name
			}
			left, right := m.nodeTestValue(nodes[i]), m.nodeTestValue(nodes[j])
			if left <= 0 || right <= 0 {
				return left > 0
			}
			if m.downloadMode {
				return left > right
			}
			return left < right
		})
	}
}

var nodeSortOptions = [...]struct{ value, label, icon string }{
	{"", "默认排序", "icons/group-sort-default.svg"},
	{"name", "按名称排序", "icons/group-sort-name.svg"},
	{"latency", "按测速结果排序", "icons/group-sort-result.svg"},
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
	next := (m.groupSortIndex(groupID) + 1) % len(nodeSortOptions)
	m.groupSort[groupID] = nodeSortOptions[next].value
	m.persistUI()
}

func setGroupSortButton(button, icon module.HTMLNode, order int) {
	option := nodeSortOptions[order]
	label := option.label + "，点击切换排序"
	button.SetAttribute("aria-label", label)
	button.SetAttribute("title", label)
	icon.SetAttribute("src", option.icon)
}

func testableNode(node *core.Node) bool {
	return node.ID != "" && !strings.HasPrefix(node.ID, "builtin:")
}

func (m *Mod) renderGroupActionLabels(sortLabel, downloadLabel module.HTMLNode, order int, groupID string) {
	sortLabel.SetText(nodeSortOptions[order].label)
	if m.testingDownload && m.testGroupID == groupID {
		downloadLabel.SetText("停止")
	} else {
		downloadLabel.SetText("测下载")
	}
}

func (m *Mod) renderGroupTestButtons(ping, download, icon module.HTMLNode, groupID string, canTest bool) {
	stop := m.testingDownload && m.testGroupID == groupID
	setDisabled(ping, !canTest || m.testing)
	setDisabled(download, !stop && (!canTest || m.testing))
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
func (m *Mod) groupSection(group nodeGroup, active map[string]string, order int, scrollID string, rendered *renderedNodeGroup) module.HTMLNode {
	section := m.templates["group-template"].Clone()
	section.RemoveAttribute("id")
	kind := "node-group"
	collapsed := m.collapsed[group.Label]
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
	sortButton.SetAttribute("id", "group-sort-"+groupID)
	setGroupSortButton(sortButton, sortIcon, order)
	ping.SetAttribute("id", "group-ping-"+groupID)
	download.SetAttribute("id", "group-download-"+groupID)
	canTest := slices.ContainsFunc(group.Nodes, testableNode)
	setDisabled(sortButton, len(group.Nodes) < 2)
	m.renderGroupTestButtons(ping, download, downloadIcon, groupID, canTest)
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
	if selected := active[group.Selector]; selected != "" {
		current.SetText(emoji.Display("已选 " + core.ProxyLabel(selected)))
		current.SetAttribute("title", core.ProxyLabel(selected))
	}
	current.RemoveAttribute("id")
	rendered.selector = group.Selector
	rendered.active = active[group.Selector]
	rendered.nodes = group.Nodes
	if collapsed {
		rendered.nodes = nil
	}
	m.renderGroupCards(rendered)
	pane.SetHidden(collapsed)
	m.nodeGroups[scrollID] = rendered
	// head keeps its generated id: it is the click target. The remaining nodes
	// must drop the template ids, or FindByID becomes ambiguous.
	releaseIDs(caret, name, count, sortIcon, downloadIcon)
	return section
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

// toggleGroup folds or unfolds one group.
func (m *Mod) toggleGroup(slug string) {
	for _, group := range m.groupNodes(m.store.NodeSnapshot()) {
		if groupSlug(group.Label) != slug {
			continue
		}
		m.collapsed[group.Label] = !m.collapsed[group.Label]
		if !m.collapsed[group.Label] {
			delete(m.collapsed, group.Label)
		}
		m.renderNodeList()
		m.persistUI()
		return
	}
}

func (m *Mod) hasCollapsedGroup(groups []nodeGroup) bool {
	return slices.ContainsFunc(groups, func(group nodeGroup) bool {
		return m.collapsed[group.Label]
	})
}

func (m *Mod) renderGroupToggle(groups []nodeGroup) {
	button, _ := m.document.FindByID("node-toggle-all")
	if len(groups) == 0 {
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
	groups := m.groupNodes(m.store.NodeSnapshot())
	if len(groups) == 0 {
		return
	}
	if m.hasCollapsedGroup(groups) {
		clear(m.collapsed)
	} else {
		for _, group := range groups {
			m.collapsed[group.Label] = true
		}
	}
	m.renderNodeList()
	m.persistUI()
}

// activeGroups prefers live selections and falls back to each group's saved
// choice while the core is unavailable. Groups never share a fallback node.
func (m *Mod) activeGroups(settings core.Settings) map[string]string {
	active := m.engine.ActiveGroups()
	if active[core.GroupName] == "" {
		active[core.GroupName] = settings.Selected
	}
	for group, selected := range settings.GroupSelections {
		if active[group] == "" {
			active[group] = selected
		}
	}
	// GLOBAL is implicit in a minimal config, so the core may not report it.
	// Its saved choice is independent from the rule-mode GCLASH selection.
	if active[core.GlobalModeGroup] == "" {
		active[core.GlobalModeGroup] = settings.GroupSelections[core.GlobalModeGroup]
	}
	return active
}

func (m *Mod) nodeRow(node *core.Node, group *renderedNodeGroup) row {
	item := row{root: m.templates["row-template"].Clone()}
	item.pick, _ = item.root.FindByID("row-pick")
	item.name, _ = item.root.FindByID("row-name")
	item.kind, _ = item.root.FindByID("row-type")
	item.delay, _ = item.root.FindByID("row-delay")
	item.name.SetText(emoji.Display(node.Name))
	protocol := strings.ToUpper(strings.TrimSpace(node.Type))
	item.kind.SetText(protocol)
	item.kind.SetAttribute("data-protocol", protocol)
	releaseIDs(item.name, item.kind)
	m.renderNodeMetric(&group.cardGrid, item.delay, node, m.downloadMode)
	class := "node-card clickable"
	if node.Name == group.active {
		class = "node-card clickable active"
	}
	item.root.RemoveAttribute("id")
	item.root.SetAttribute("class", class)
	item.pick.SetAttribute("id", "pick-"+group.selector+"|"+node.ID)
	item.pick.SetAttribute("title", "点击将 "+core.ProxyLabel(group.selector)+" 切换到 "+node.Name)
	item.pick.SetAttribute("aria-label", node.Name)
	item.pick.SetAttribute("aria-pressed", strconv.FormatBool(node.Name == group.active))
	return item
}
