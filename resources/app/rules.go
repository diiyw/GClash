package app

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gclash/core"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix/input"
	"github.com/onix-engine/onix/module"
)

type ruleSourceResult struct {
	action string
	count  int
	err    error
}

func (m *Mod) setRuleSourceStatus(text string) {
	if node, ok := m.document.FindByID("rule-source-status"); ok {
		node.SetText(emoji.Display(text))
	}
}

func (m *Mod) addRuleSource() {
	address := strings.TrimSpace(m.ruleSourceURL)
	if address == "" {
		m.setRuleSourceStatus("请填写规则集 URL")
		return
	}
	m.setRuleSourceStatus("正在下载规则集…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		rules, err := m.engine.AddRuleSource(ctx, core.RuleSubscription{URL: address, Interval: 24})
		m.ruleSourceResults <- ruleSourceResult{action: "添加规则集", count: len(rules), err: err}
	}()
	m.ruleSourceURL = ""
	m.resetInput("rule-source-url-slot", "rule-source-url", "远程规则 URL（YAML、文本或 .mrs）")
}

func (m *Mod) ruleSource(index int) (core.RuleSubscription, bool) {
	sources := m.store.RuleSourceSummaries()
	if index < 0 || index >= len(sources) {
		return core.RuleSubscription{}, false
	}
	return sources[index].RuleSubscription, true
}

func (m *Mod) toggleRuleSource(id string) {
	source, ok := m.ruleSource(indexSuffix(id, "rule-source-toggle-"))
	if !ok {
		return
	}
	enabled := !source.Enabled
	if err := m.store.SetRuleSourceEnabled(source.ID, enabled); err != nil {
		m.setRuleSourceStatus(err.Error())
		return
	}
	m.renderRuleViews()
	m.renderSwitch(id, enabled)
	if err := m.engine.Apply(); err != nil {
		m.setRuleSourceStatus("状态已保存，应用失败：" + err.Error())
		return
	}
	m.setRuleSourceStatus("规则集已" + onOff(enabled))
}

func (m *Mod) deleteRuleSource(index int) {
	source, ok := m.ruleSource(index)
	if !ok {
		return
	}
	if err := m.store.DeleteRuleSource(source.ID); err != nil {
		m.setRuleSourceStatus(err.Error())
		return
	}
	m.renderRuleViews()
	if err := m.engine.Apply(); err != nil {
		m.setRuleSourceStatus("已删除，应用失败：" + err.Error())
		return
	}
	m.setRuleSourceStatus("已删除规则集 " + source.Name)
}

func (m *Mod) refreshRuleSource(index int) {
	source, ok := m.ruleSource(index)
	if !ok {
		return
	}
	m.setRuleSourceStatus("正在更新 " + source.Name + "…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		rules, err := m.engine.RefreshRuleSource(ctx, source.ID)
		m.ruleSourceResults <- ruleSourceResult{action: "规则集更新", count: len(rules), err: err}
	}()
}

func (m *Mod) renderRuleSources() {
	list, ok := m.lists["rule-source-list"]
	if !ok {
		return
	}
	list.Clear()
	for index, source := range m.store.RuleSourceSummaries() {
		item := m.templates["rule-source-template"].Clone()
		item.RemoveAttribute("id")
		name, _ := item.FindByID("source-name")
		name.SetText(emoji.Display(source.Name))
		name.SetAttribute("title", source.URL)
		count, _ := item.FindByID("source-count")
		label := fmt.Sprintf("%d 条", source.RuleCount)
		if source.Format == "mrs" {
			label = "MRS"
		}
		if source.LastError != "" {
			label = "更新失败"
			item.SetAttribute("title", source.LastError)
		}
		count.SetText(label)
		stamp, _ := item.FindByID("source-time")
		if source.UpdatedAt.IsZero() {
			stamp.SetText("未更新")
		} else {
			stamp.SetText(timeAgo(source.UpdatedAt))
		}
		toggle, _ := item.FindByID("source-toggle")
		toggle.SetAttribute("id", "rule-source-toggle-"+strconv.Itoa(index))
		setSwitch(toggle, source.Enabled)
		refresh, _ := item.FindByID("source-refresh")
		refresh.SetAttribute("id", "rule-source-refresh-"+strconv.Itoa(index))
		remove, _ := item.FindByID("source-delete")
		remove.SetAttribute("id", "rule-source-delete-"+strconv.Itoa(index))
		releaseIDs(name, count, stamp)
		list.Append(item)
	}
}

func (m *Mod) renderRuleProviderStatus() {
	providers := m.engine.CoreRuleProviders()
	node, ok := m.document.FindByID("rule-provider-status")
	if !ok {
		return
	}
	switch {
	case providers == nil:
		node.SetText("")
	case len(providers) == 0:
		node.SetText("内核没有管理中的规则提供者")
	default:
		names := make([]string, 0, len(providers))
		total := 0
		for name, provider := range providers {
			names = append(names, name)
			total += provider.RuleCount
		}
		sort.Strings(names)
		node.SetText(emoji.Display(fmt.Sprintf("内核规则提供者 %d 个 · 共 %d 条规则：%s", len(providers), total, strings.Join(names, "、 "))))
	}
}

// ruleType is one entry of the 规则类型 selector: the mihomo rule type plus a
// Chinese explanation shown in the dropdown.
type ruleType struct {
	Kind string
	Hint string
}

// ruleTypes are the rule kinds the add dialog offers.
var ruleTypes = []ruleType{
	{"DOMAIN", "域名 完整匹配"},
	{"DOMAIN-SUFFIX", "域名 后缀匹配"},
	{"DOMAIN-KEYWORD", "域名 关键字"},
	{"DOMAIN-REGEX", "域名 正则"},
	{"IP-CIDR", "目标 IPv4 网段"},
	{"IP-CIDR6", "目标 IPv6 网段"},
	{"GEOIP", "目标 IP 国家代码"},
	{"GEOSITE", "目标网站分类"},
	{"SRC-IP-CIDR", "来源 IP 网段"},
	{"SRC-GEOIP", "来源 IP 国家代码"},
	{"IP-ASN", "目标 IP 运营商"},
	{"PROCESS-NAME", "进程名"},
	{"PROCESS-PATH", "进程完整路径"},
	{"DST-PORT", "目标端口"},
	{"SRC-PORT", "来源端口"},
}

// rulePolicy is one entry of the 代理策略 selector. A policy points at a
// group (mihomo proxy-group), not at an individual node, so switching the
// group's active node later still applies to the rule.
type rulePolicy struct {
	Name string
	Hint string
}

// openRuleDialog fills the type and policy selectors and shows the dialog.
func (m *Mod) openRuleDialog() {
	types, ok := m.document.FindByID("rule-type")
	if ok {
		types.Clear()
		for _, entry := range ruleTypes {
			option := m.templates["dialog-option-template"].Clone()
			option.RemoveAttribute("id")
			option.SetAttribute("value", entry.Kind)
			option.SetText(entry.Kind + " " + entry.Hint)
			types.Append(option)
		}
		if m.draftRuleType == "" {
			m.draftRuleType = ruleTypes[1].Kind
		}
		types.SetSelectedIndex(ruleTypeIndex(m.draftRuleType))
	}
	policies, ok := m.document.FindByID("rule-policy")
	if ok {
		options := m.policyOptions()
		policies.Clear()
		for index, entry := range options {
			option := m.templates["dialog-option-template"].Clone()
			option.RemoveAttribute("id")
			option.SetAttribute("value", strconv.Itoa(index))
			// A policy without a hint shows its bare name, with no trailing
			// space and no group type glued to it.
			label := core.ProxyLabel(entry.Name)
			if entry.Hint != "" {
				label += " " + entry.Hint
			}
			option.SetText(emoji.Display(label))
			policies.Append(option)
		}
		if m.draftRulePolicy == "" {
			m.draftRulePolicy = "0"
		}
		selected := 0
		if value, err := strconv.Atoi(m.draftRulePolicy); err == nil && value >= 0 && value < len(options) {
			selected = value
		}
		policies.SetSelectedIndex(selected)
	}
	if node, ok := m.document.FindByID("rule-content"); ok {
		node.SetAttribute("value", m.ruleContentDraft)
	}
	if node, ok := m.document.FindByID("rule-dialog"); ok {
		node.SetHidden(false)
	}
}

// closeRuleDialog hides the add-rule dialog.
func (m *Mod) closeRuleDialog() {
	if node, ok := m.document.FindByID("rule-dialog"); ok {
		node.SetHidden(true)
	}
}

// policyOptions lists every outbound a new rule may point at: the built-ins,
// the GCLASH selector and every proxy-group the subscriptions shipped. Picking
// a group instead of a node means the rule follows the group's active node.
func (m *Mod) policyOptions() []rulePolicy {
	state := m.store.NodeSnapshot()
	options := []rulePolicy{
		{Name: "DIRECT", Hint: "直连 不经代理"},
		{Name: "REJECT", Hint: "拒绝 断开连接"},
		{Name: core.GroupName},
	}
	seen := map[string]bool{core.GroupName: true}
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for _, group := range sub.Groups {
			if seen[group.Name] {
				continue
			}
			seen[group.Name] = true
			// The group type (select/url-test/...) is noise in this dropdown:
			// it lists what a rule may point at, so the bare group name reads
			// best and the type never hides part of it.
			options = append(options, rulePolicy{Name: group.Name})
		}
	}
	return options
}

// ruleTypeIndex finds the dropdown position of a rule type by kind.
func ruleTypeIndex(kind string) int {
	for index, entry := range ruleTypes {
		if entry.Kind == kind {
			return index
		}
	}
	return 0
}

// saveRuleDialog validates the dialog draft and appends the rule.
func (m *Mod) saveRuleDialog() {
	content := strings.TrimSpace(m.ruleContentDraft)
	if content == "" {
		m.setDialogStatus("请填写代理内容")
		return
	}
	index, err := strconv.Atoi(m.draftRulePolicy)
	if err != nil {
		m.setDialogStatus("代理策略无效")
		return
	}
	options := m.policyOptions()
	if index < 0 || index >= len(options) {
		m.setDialogStatus("代理策略无效")
		return
	}
	draft := m.draftRuleType + "," + content + "," + options[index].Name
	if _, err := core.ParseRules([]byte(draft)); err != nil {
		m.setDialogStatus("规则无效：" + err.Error())
		return
	}
	rules := append(m.store.SettingsSnapshot().ExtraRules, draft)
	if err := m.engine.SetExtraRules(rules); err != nil {
		m.setDialogStatus("保存失败：" + err.Error())
		return
	}
	m.ruleContentDraft = ""
	if node, ok := m.document.FindByID("rule-content"); ok {
		node.SetAttribute("value", "")
	}
	m.closeRuleDialog()
	m.setStatus("已添加规则 " + draft)
	m.renderRuleViews()
}

// deleteExtraRule removes one hand-written rule by index.
func (m *Mod) deleteExtraRule(index int) {
	rules := m.store.SettingsSnapshot().ExtraRules
	if index < 0 || index >= len(rules) {
		return
	}
	rules = slices.Delete(rules, index, index+1)
	if err := m.engine.SetExtraRules(rules); err != nil {
		m.setStatus("删除规则失败：" + err.Error())
		return
	}
	m.setStatus("已删除规则")
	// The deleted row shifts the rest up, so the old highlight index would
	// point at a different rule after the redraw.
	m.selectedRule = -1
	m.renderRuleViews()
}

// deleteRuleFromMenu removes the rule the open context menu points at. Only
// hand-written rules can be deleted, which the menu itself already enforces.
func (m *Mod) deleteRuleFromMenu() {
	index := m.rules.extraIndex(m.ruleMenuRow)
	m.closeRuleMenu()
	if index >= 0 {
		m.deleteExtraRule(index)
	}
}

func (m *Mod) setDialogStatus(text string) {
	if node, ok := m.document.FindByID("rule-dialog-status"); ok {
		node.SetText(emoji.Display(text))
	}
}

// ruleRow is one rendered line of the merged rule list.
type ruleRow struct {
	root    module.HTMLNode
	order   module.HTMLNode
	kind    module.HTMLNode
	details module.HTMLNode
	origin  module.HTMLNode
	del     module.HTMLNode
}

// ruleRowAt returns the visible rule row under the HTML-surface point, or -1.
func (m *Mod) ruleRowAt(content *module.Content, x, y float32) int {
	pane, ok := content.HTMLNode(content.Root(), "rule-scroll")
	if !ok {
		return -1
	}
	viewport, ok := pane.Bounds()
	if !ok || x < viewport.X || x >= viewport.X+viewport.Width || y < viewport.Y || y >= viewport.Y+viewport.Height {
		return -1
	}
	// Row bounds use layout coordinates even after the body has scrolled.
	if area, ok := pane.ScrollContainer(); ok {
		offset, _ := content.ScrollOffset(area)
		y += offset.Y()
	}
	for index, row := range m.rules.rows {
		rect, ok := row.Bounds()
		if !ok {
			continue
		}
		if x >= rect.X && x < rect.X+rect.Width && y >= rect.Y && y < rect.Y+rect.Height {
			return m.rules.first + index
		}
	}
	return -1
}

// selectRule highlights one rendered rule row and clears the previous one.
func (m *Mod) selectRule(index int) {
	if index == m.selectedRule {
		return
	}
	if i := m.selectedRule - m.rules.first; i >= 0 && i < len(m.rules.rows) {
		m.rules.rows[i].RemoveAttribute("class")
	}
	m.selectedRule = index
	if i := index - m.rules.first; i >= 0 && i < len(m.rules.rows) {
		m.rules.rows[i].SetAttribute("class", "rule-selected")
	}
}

// openRuleMenu shows the context menu for one row, delete enabled only for
// hand-written rules, and keeps the row highlighted while it is open.
func (m *Mod) openRuleMenu(index int, x, y float32) {
	m.selectRule(index)
	m.ruleMenuRow = index
	m.ruleMenuOpen = true
	menu, ok := m.document.FindByID("rule-menu")
	if !ok {
		return
	}
	extra := m.rules.extraIndex(index)
	if del, ok := m.document.FindByID("rule-menu-delete"); ok {
		del.SetHidden(extra < 0)
	}
	if hint, ok := m.document.FindByID("rule-menu-hint"); ok {
		hint.SetHidden(extra >= 0)
	}
	m.positionContextMenu(menu, x, y, 42)
	menu.SetHidden(false)
}

// closeRuleMenu hides the context menu and its row highlight.
func (m *Mod) closeRuleMenu() {
	if !m.ruleMenuOpen {
		return
	}
	m.ruleMenuOpen = false
	m.ruleMenuRow = -1
	if menu, ok := m.document.FindByID("rule-menu"); ok {
		menu.SetHidden(true)
	}
	m.selectRule(-1)
}

// pollRulePointer maps left and right mouse presses to rule rows: a left
// click highlights the row, a right click highlights it and opens the
// context menu. DOM events reach only control elements, so the table rows
// are hit-tested through the input snapshot instead.
func (m *Mod) pollRulePointer(c *module.Context) {
	if m.currentView != "rules" {
		if m.ruleMenuOpen {
			m.closeRuleMenu()
		}
		return
	}
	in, ok := c.Content().Resource[*input.State]()
	if !ok || in == nil {
		return
	}
	pointer := in.Pointer()
	if in.MousePressed(input.MouseRight) {
		if row := m.ruleRowAt(c.Content(), pointer.X, pointer.Y); row >= 0 {
			m.openRuleMenu(row, pointer.X, pointer.Y)
		} else {
			m.closeRuleMenu()
		}
		return
	}
	if in.MousePressed(input.MouseLeft) {
		menu, menuOK := m.document.FindByID("rule-menu")
		if m.ruleMenuOpen && menuOK {
			if rect, valid := menu.Bounds(); valid &&
				pointer.X >= rect.X && pointer.X < rect.X+rect.Width &&
				pointer.Y >= rect.Y && pointer.Y < rect.Y+rect.Height {
				// The click lands on a menu control; its own DOM click event
				// carries the action, so this press must not close the menu.
				return
			}
			m.closeRuleMenu()
		}
		if row := m.ruleRowAt(c.Content(), pointer.X, pointer.Y); row >= 0 {
			m.selectRule(row)
		} else {
			m.selectRule(-1)
		}
	}
	if in.KeyPressed(input.KeyEscape) && m.ruleMenuOpen {
		m.closeRuleMenu()
	}
}

// renderRuleViews paints the merged rule list of the rules page: every rule of
// the generated config in evaluation order, filtered by the search box.
func (m *Mod) renderRuleViews() {
	m.rules.list = m.store.RuleList()
	m.renderRuleTypeFilter(m.rules.list)
	m.filterRules()
}

func (m *Mod) filterRules() {
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	m.closeRuleMenu()
	m.selectedRule = -1
	m.rules.filter(m.ruleQuery, m.ruleTypeFilter)
	m.renderRuleRows()
	if empty, ok := m.document.FindByID("rule-empty"); ok {
		text := "还没有规则"
		if strings.TrimSpace(m.ruleQuery) != "" {
			text = "没有匹配的规则"
		}
		empty.SetText(text)
		empty.SetHidden(m.rules.count > 0)
	}
	total := m.rules.list.Len()
	if total == m.rules.count {
		set("rule-list-count", strconv.Itoa(m.rules.count)+" 条")
		return
	}
	set("rule-list-count", fmt.Sprintf("%d / %d 条", m.rules.count, total))
}

// renderRuleTypeFilter fills the type dropdown with every rule kind currently
// on the table and keeps the chosen one selected across redraws.
func (m *Mod) renderRuleTypeFilter(entries core.RuleList) {
	selectNode, ok := m.document.FindByID("rule-type-filter")
	if !ok {
		return
	}
	kinds := ruleKinds(entries)
	current := m.ruleTypeFilter
	selectNode.Clear()
	for _, kind := range append([]string{""}, kinds...) {
		option := m.templates["rule-type-option-template"].Clone()
		option.RemoveAttribute("id")
		option.SetAttribute("value", kind)
		if kind == "" {
			option.SetText("全部类型")
		} else {
			option.SetText(kind)
		}
		selectNode.Append(option)
	}
	// A kind the table no longer carries falls back to "全部类型" instead of
	// silently hiding every row.
	if current != "" && !slices.Contains(kinds, current) {
		current = ""
		m.ruleTypeFilter = ""
	}
	index := 0
	for position, kind := range kinds {
		if kind == current {
			index = position + 1
			break
		}
	}
	selectNode.SetSelectedIndex(index)
}

// ruleKinds lists the distinct rule kinds of the table, sorted.
func ruleKinds(entries core.RuleList) []string {
	seen := map[string]bool{}
	kinds := make([]string, 0, 8)
	for i := range entries.Len() {
		kind := entries.At(i).Kind()
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

func (m *Mod) ruleRow(index int, entry core.RuleEntry) module.HTMLNode {
	item := ruleRow{root: m.templates["rule-row-template"].Clone()}
	item.order, _ = item.root.FindByID("rule-order")
	item.kind, _ = item.root.FindByID("rule-kind")
	item.details, _ = item.root.FindByID("rule-details")
	item.origin, _ = item.root.FindByID("rule-origin")
	item.del, _ = item.root.FindByID("rule-delete")

	rule := entry.DisplayRule()
	kind, details, _ := strings.Cut(rule, ",")
	kind = strings.TrimSpace(kind)
	item.order.SetText(strconv.Itoa(index + 1))
	item.kind.SetText(kind)
	item.details.SetText(emoji.Display(strings.TrimSpace(details)))
	if entry.Origin == core.RuleOriginMatch {
		item.details.SetAttribute("class", "rule-rule rule-match")
	}
	label := entry.Origin
	switch entry.Origin {
	case core.RuleOriginSource:
		label = "规则源 · " + entry.Source
	case core.RuleOriginSubscription:
		label = "订阅 · " + entry.Source
	case core.RuleOriginExtra:
		label = "新增"
	case core.RuleOriginBuiltin:
		label = entry.Source
	case core.RuleOriginMatch:
		label = "终止"
		if entry.Source != "GClash" {
			label = "订阅 · " + entry.Source
		}
	}
	item.origin.SetText(emoji.Display(label))
	item.root.RemoveAttribute("id")
	item.details.SetAttribute("title", rule)
	item.kind.SetAttribute("title", kind)
	item.origin.SetAttribute("title", label)
	releaseIDs(item.order, item.kind, item.details, item.origin)
	if entry.Origin == core.RuleOriginExtra && entry.Index >= 0 {
		item.del.SetAttribute("id", "extrarule-del-"+strconv.Itoa(entry.Index))
		item.del.SetAttribute("title", "删除这条规则")
	} else {
		// Rows repeat in the document, so the id stays unique even though the
		// control is hidden.
		item.del.SetAttribute("id", "rule-locked-"+strconv.Itoa(index))
		item.del.SetHidden(true)
	}
	return item.root
}
