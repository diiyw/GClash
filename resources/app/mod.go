// Package app implements the GClash desktop UI. It is an Onix UI module: the
// HTML page in app.html is the entire view, and this file wires DOM events to
// package core, which owns the mihomo child process.
package app

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"gclash/core"

	"github.com/diiyw/onix/module"
	htmlui "github.com/diiyw/onix/ui/html"
)

// row collects the DOM handles of one cloned list row.
type row struct {
	root  module.HTMLNode
	name  module.HTMLNode
	kind  module.HTMLNode
	delay module.HTMLNode
	dot   module.HTMLNode
	count module.HTMLNode
	state module.HTMLNode
	pick  module.HTMLNode
	del   module.HTMLNode
	url   module.HTMLNode
}

// Mod owns the UI state of one GClash window.
type Mod struct {
	store  *core.Store
	engine *core.Engine

	document  module.HTMLNode
	templates map[string]module.HTMLNode
	lists     map[string]module.HTMLNode

	// Drafts hold authored input values between HTML change events.
	draftSubURL     string
	draftRuleType   string
	draftRulePolicy string
	draftNodes      string
	// quickGroup is the proxy-group whose nodes the overview currently shows.
	quickGroup string
	// ruleContentDraft holds the add-rule dialog's content input.
	ruleContentDraft string

	settings    core.Settings
	setPort     string
	setControl  string
	setSecret   string
	setLog      string
	setTestURL  string
	setTimeout  string
	setCore     string
	setAllowLan bool
	setIPv6     bool
	setUnified  bool

	coreVersion string
	// installing is set while the core is being downloaded; Update polls the
	// installer so the progress bar keeps moving without blocking a frame.
	installing bool

	// currentView is the visible page, used to skip work for hidden views.
	currentView string
	// logSource filters the log view: "all", "core" or "gui".
	logSource string
	logSeen   int
	logRender time.Time

	// trafficSeen makes the traffic page repaint only when something changed.
	trafficSeen string
	trafficTick time.Time
	// trafficSort is "", "upload" or "download"; descending toggles ascending.
	trafficSort      string
	trafficAscending bool

	// testing is set while the latency sweep runs in the background.
	testing bool
	// testSeen drives the spinner that stands in for the delay numbers.
	testSeen     int
	lastTestTick time.Time
	// delayCells holds the delay spans of the rows currently on screen.
	delayCells []module.HTMLNode
	// collapsed records which node groups the user folded away. The key is the
	// group label, so a collapse survives a redraw.
	collapsed map[string]bool

	mu       sync.Mutex
	lastTick time.Time

	// fetchResults carries background subscription refreshes back to Update,
	// so network work never blocks the render loop.
	fetchResults   chan fetchResult
	installResults chan installResult
	delayResults   chan map[string]int
}

type installResult struct {
	err error
}

// fetchResult reports one finished subscription refresh.
type fetchResult struct {
	name  string
	nodes int
	err   error
}

// AutoInstallEnv disables the automatic core download when set to "0".
const AutoInstallEnv = "GCLASH_NO_AUTO_INSTALL"

// Install builds the UI and starts the engine with the persisted settings.
func (m *Mod) Install(c *module.Context) error {
	document, err := module.HTML(c, c.Root())
	if err != nil {
		return err
	}
	m.document = document
	store, err := core.Open("")
	if err != nil {
		return err
	}
	m.store = store
	m.engine = core.NewEngine(store)
	m.settings = store.Snapshot().Settings
	m.applySettingsDraft(m.settings)

	m.fetchResults = make(chan fetchResult, 8)
	m.installResults = make(chan installResult, 1)
	m.delayResults = make(chan map[string]int, 1)
	m.logSource = "all"
	m.templates = make(map[string]module.HTMLNode, 5)
	m.lists = make(map[string]module.HTMLNode, 4)
	m.collapsed = make(map[string]bool)
	for _, entry := range []struct{ id, template string }{
		{"node-list", "row-template"},
		{"quick-list", "quick-template"},
		{"sub-list", "sub-template"},
		{"node-groups", "group-template"},
		{"traffic-list", "traffic-row-template"},
	} {
		list, ok := document.FindByID(entry.id)
		if !ok {
			return fmt.Errorf("gclash: missing list %q", entry.id)
		}
		template, ok := document.FindByID(entry.template)
		if !ok {
			return fmt.Errorf("gclash: missing template %q", entry.template)
		}
		m.lists[entry.id] = list
		m.templates[entry.template] = template
	}
	for _, id := range []string{"quick-group-option-template", "dialog-option-template"} {
		option, ok := document.FindByID(id)
		if !ok {
			return fmt.Errorf("gclash: missing option template %q", id)
		}
		m.templates[id] = option
	}
	// The core is a separate executable, so its version comes from the
	// binary itself. A missing core must not stop the window from opening.
	if version, err := m.engine.DetectVersion(); err == nil {
		m.coreVersion = version
	} else {
		m.setStatus(err.Error())
	}
	m.renderCoreVersion()
	if node, ok := document.FindByID("config-path"); ok {
		node.SetText("配置：" + store.Path())
	}
	m.showView("overview")
	m.renderAll()

	// Bring the core up immediately so the first window already shows state.
	applyErr := m.engine.Apply()
	if applyErr != nil {
		m.setStatus("内核启动失败：" + applyErr.Error())
	}
	// A missing core is installed automatically: the window stays usable and
	// the download progress is rendered in the banner and the settings card.
	if m.engine.Enabled && m.engine.MissingCore() && os.Getenv(AutoInstallEnv) != "0" {
		m.installCore()
	}
	m.renderCoreInstall()
	m.refreshStatus()
	// Apply starts the core after the initial render. Redraw now so the
	// selector's saved/current node is highlighted on the first overview view.
	m.renderNodeList()
	m.renderQuickList()
	return nil
}

// Update refreshes live statistics about once per second and drains finished
// background subscription refreshes. Everything the counters need comes from
// the core's REST API, so a stat refresh is one background request.
func (m *Mod) Update(_ *module.Context, _ module.Tick) error {
	drained := false
	for len(m.fetchResults) > 0 {
		result := <-m.fetchResults
		drained = true
		if result.err != nil {
			m.setStatus("订阅更新失败：" + result.err.Error())
			continue
		}
		m.setStatus(fmt.Sprintf("%s 更新完成，共 %d 个节点", result.name, result.nodes))
	}
	if m.currentView == "rules" {
		m.renderRuleViews()
	}
	for len(m.installResults) > 0 {
		m.finishInstall(<-m.installResults)
		drained = true
	}
	for len(m.delayResults) > 0 {
		m.finishDelayTest(<-m.delayResults)
		drained = true
	}
	if m.testing {
		m.tickTesting()
	}
	if m.installing {
		m.renderCoreInstall()
	}
	m.refreshLogs()
	m.refreshTraffic()
	if drained {
		m.renderAll()
	}
	m.mu.Lock()
	if time.Since(m.lastTick) < 900*time.Millisecond {
		m.mu.Unlock()
		return nil
	}
	m.lastTick = time.Now()
	m.mu.Unlock()
	go m.engine.RefreshStats()
	m.refreshStatus()
	return nil
}

// Destroy stops the core and removes system side effects.
func (m *Mod) Destroy(*module.Context) error {
	if m.engine == nil {
		return nil
	}
	return m.engine.Shutdown()
}

// OnMessage handles DOM clicks and form value changes.
func (m *Mod) OnMessage(_ *module.Context, message module.Message) error {
	if message.Topic != module.InputTopic {
		return nil
	}
	event, ok := message.Value[module.Input]()
	if !ok {
		return module.ErrType
	}
	switch event.HTMLKind {
	case htmlui.EventClick:
		return m.onClick(event.HTMLID)
	case htmlui.EventInput, htmlui.EventChange:
		m.onChange(event.HTMLID, event.Value)
	}
	return nil
}

func (m *Mod) onClick(id string) error {
	handled := true
	switch id {
	case "nav-overview":
		m.showView("overview")
	case "nav-nodes":
		m.showView("nodes")
	case "nav-subs":
		m.showView("subscriptions")
	case "nav-rules":
		m.showView("rules")
	case "nav-traffic":
		m.showView("traffic")
	case "nav-logs":
		m.showView("logs")
	case "nav-settings":
		m.showView("settings")
	case "mode-rule":
		m.setMode(core.ModeRule)
	case "mode-global":
		m.setMode(core.ModeGlobal)
	case "mode-direct":
		m.setMode(core.ModeDirect)
	case "toggle-sysproxy":
		m.toggleSystemProxy()
	case "toggle-tun":
		m.toggleTun()
	case "quick-test", "node-test":
		m.testDelay()
	case "node-add":
		m.importNodes()
	case "node-clear":
		m.clearNodeDraft()
	case "sub-add":
		m.addSubscription()
	case "sub-refresh-all":
		m.refreshAll()
	case "rule-add":
		m.openRuleDialog()
	case "rule-dialog-close", "rule-dialog-cancel":
		m.closeRuleDialog()
	case "rule-dialog-save":
		m.saveRuleDialog()
	case "set-save":
		m.saveSettings()
	case "core-refresh":
		m.redetectCore()
	case "log-src-all":
		m.logSource = "all"
		m.renderLogs()
	case "log-src-core":
		m.logSource = "core"
		m.renderLogs()
	case "log-src-gui":
		m.logSource = "gui"
		m.renderLogs()
	case "traffic-sort-upload", "traffic-sort-download":
		field := strings.TrimPrefix(id, "traffic-sort-")
		if m.trafficSort == field {
			if m.trafficAscending {
				m.trafficSort = ""
				m.trafficAscending = false
			} else {
				m.trafficAscending = true
			}
		} else {
			m.trafficSort = field
			m.trafficAscending = false
		}
		m.renderTraffic()
	case "traffic-clear":
		m.engine.ClearTrafficHistory()
		m.renderTraffic()
	case "set-record-traffic":
		if err := m.engine.SetTrafficEnabled(!m.engine.TrafficEnabled()); err != nil {
			m.setStatus(err.Error())
		}
		m.renderTrafficSwitch()
	case "log-refresh":
		m.logSeen = -1
		m.renderLogs()
	case "log-clear":
		m.engine.Logs().Clear()
		m.logSeen = -1
		m.renderLogs()
	case "core-install", "core-install-banner":
		m.installCore()
	case "set-lan":
		m.setAllowLan = !m.setAllowLan
		m.renderSwitch("set-lan", m.setAllowLan)
	case "set-ipv6":
		m.setIPv6 = !m.setIPv6
		m.renderSwitch("set-ipv6", m.setIPv6)
	case "set-unified":
		m.setUnified = !m.setUnified
		m.renderSwitch("set-unified", m.setUnified)
	default:
		handled = m.onRowClick(id)
	}
	if handled {
		m.renderAll()
	}
	return nil
}

// onRowClick resolves the dynamically assigned row ids.
func (m *Mod) onRowClick(id string) bool {
	switch {
	// Grouped cards are addressed by node id, because collapsing a group and
	// reordering the grid means a screen position no longer maps to a slice
	// index.
	case strings.HasPrefix(id, "pick-"):
		parts := strings.SplitN(strings.TrimPrefix(id, "pick-"), "|", 2)
		if len(parts) == 2 {
			m.pickNodeByID(parts[0], parts[1])
		}
	case strings.HasPrefix(id, "quick-"):
		parts := strings.SplitN(strings.TrimPrefix(id, "quick-"), "|", 2)
		if len(parts) == 2 {
			m.pickNodeByID(parts[0], parts[1])
		}
	case strings.HasPrefix(id, "delnode-"):
		m.deleteNodeByID(strings.TrimPrefix(id, "delnode-"))
	case strings.HasPrefix(id, "group-toggle-"):
		m.toggleGroup(strings.TrimPrefix(id, "group-toggle-"))
	case id == "node-collapse-all":
		m.collapseAll()
	case id == "node-expand-all":
		m.expandAll()
	case strings.HasPrefix(id, "sub-refresh-"):
		m.refreshSubscription(indexSuffix(id, "sub-refresh-"))
	case strings.HasPrefix(id, "sub-del-"):
		m.deleteSubscription(indexSuffix(id, "sub-del-"))
	case strings.HasPrefix(id, "extrarule-del-"):
		m.deleteExtraRule(indexSuffix(id, "extrarule-del-"))
	default:
		return false
	}
	return true
}

func indexSuffix(id, prefix string) int {
	value, err := strconv.Atoi(strings.TrimPrefix(id, prefix))
	if err != nil {
		return -1
	}
	return value
}

func (m *Mod) onChange(id, value string) {
	switch id {
	case "quick-group":
		index, err := strconv.Atoi(value)
		if err != nil {
			return
		}
		groups := m.groupNodes(m.store.Snapshot())
		if index >= 0 && index < len(groups) {
			m.quickGroup = groups[index].Label
			m.renderQuickList()
		}
	case "node-input":
		m.draftNodes = value
	case "sub-url":
		m.draftSubURL = value
	case "rule-type":
		m.draftRuleType = value
	case "rule-policy":
		m.draftRulePolicy = value
	case "rule-content":
		m.ruleContentDraft = value
	case "set-port":
		m.setPort = value
	case "set-controller":
		m.setControl = value
	case "set-secret":
		m.setSecret = value
	case "set-log":
		m.setLog = value
	case "set-test-url":
		m.setTestURL = value
	case "set-timeout":
		m.setTimeout = value
	case "set-core":
		m.setCore = value
	}
}

// navItem is one sidebar entry: the view it opens, its button and the SVG it
// carries. The active variant of the icon is a second file with an -active
// suffix, because an SVG's colour is baked in at rasterization time.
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
	m.currentView = view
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
	for _, nav := range navItems {
		node, ok := m.document.FindByID(nav.id)
		if !ok {
			continue
		}
		class, icon := "nav", "icons/"+nav.icon+".svg"
		if nav.view == view {
			class, icon = "nav active", "icons/"+nav.icon+"-active.svg"
		}
		node.SetAttribute("class", class)
		// The rasterizer bakes the SVG paint in, so the accent variant is a
		// separate file and only the source swaps.
		if image, ok := m.document.FindByID(nav.id + "-icon"); ok {
			image.SetAttribute("src", icon)
		}
	}
	if view == "settings" {
		m.renderSettingsForm()
	}
	if view == "logs" {
		m.logSeen = -1
		m.renderLogs()
	}
	if view == "rules" {
		m.renderRuleViews()
	}
	if view == "traffic" {
		m.trafficSeen = ""
		m.renderTraffic()
	}
	if view == "settings" {
		m.renderSettingsForm()
	}
}

func (m *Mod) setMode(mode core.Mode) {
	if err := m.engine.SetMode(mode); err != nil {
		m.setStatus("切换模式失败：" + err.Error())
		return
	}
	m.settings.Mode = mode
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
	next := !m.settings.SystemProxy
	if err := m.engine.SetSystemProxy(next); err != nil {
		m.setStatus("系统代理：" + err.Error())
		return
	}
	m.settings.SystemProxy = next
	m.setStatus("系统代理已" + onOff(next))
}

func (m *Mod) toggleTun() {
	next := !m.settings.Tun
	if err := m.engine.SetTun(next); err != nil {
		m.setStatus("TUN：" + err.Error())
		return
	}
	m.settings.Tun = next
	m.setStatus("TUN 已" + onOff(next))
}

func onOff(value bool) string {
	if value {
		return "开启"
	}
	return "关闭"
}

// testDelay runs the whole-node latency sweep in the background so the window
// keeps animating while it works; the result comes back through delayResults.
func (m *Mod) testDelay() {
	if m.testing {
		return
	}
	if !m.engine.Enabled {
		m.setStatus("内核未运行，无法测试延迟")
		return
	}
	m.testing = true
	m.testSeen = -1
	m.setStatus("正在测试全部节点延迟…")
	m.renderTesting()
	// Rebuild the list so the delay cells are registered and can show the
	// spinner; without this the pane keeps the stale numbers until the sweep
	// finishes.
	m.renderNodeList()
	m.renderQuickList()
	go func() {
		results := m.engine.TestAll()
		m.delayResults <- results
	}()
}

// finishDelayTest stores the latencies and reports the outcome.
func (m *Mod) finishDelayTest(results map[string]int) {
	m.testing = false
	m.renderTesting()
	if results == nil {
		m.setStatus("延迟测试失败：内核没有返回结果")
		m.renderNodeList()
		m.renderQuickList()
		return
	}
	if err := m.store.Update(func(state *core.State) error {
		for index := range state.Nodes {
			if delay, ok := results[state.Nodes[index].Name]; ok {
				state.Nodes[index].Delay = delay
			}
		}
		return nil
	}); err != nil {
		m.setStatus(err.Error())
		return
	}
	alive := 0
	for _, delay := range results {
		if delay > 0 {
			alive++
		}
	}
	m.setStatus(fmt.Sprintf("延迟测试完成：%d 个可用 / 共 %d 个", alive, len(results)))
	m.renderNodeList()
	m.renderQuickList()
}

// spinnerFrames is the four-step glyph cycle shown while a sweep runs.
var spinnerFrames = [...]string{"◐", "◓", "◑", "◒"}

// spinnerFrame picks the glyph for a step, tolerating a negative step.
func spinnerFrame(step int) string {
	if step < 0 {
		step = 0
	}
	return spinnerFrames[step%len(spinnerFrames)]
}

// tickTesting advances the in-progress spinner. It rewrites only the delay
// cells, so the rest of the list is not rebuilt on every frame.
func (m *Mod) tickTesting() {
	if time.Since(m.lastTestTick) < 220*time.Millisecond {
		return
	}
	m.lastTestTick = time.Now()
	m.testSeen++
	m.paintTestingCells()
}

// paintTestingCells replaces the delay numbers with the current spinner frame.
func (m *Mod) paintTestingCells() {
	frame := spinnerFrame(m.testSeen)
	for _, node := range m.delayCells {
		node.SetText(frame)
		node.SetAttribute("class", "delay testing")
	}
}

// renderTesting animates the sweep: the buttons pulse while it runs and the
// delay cells show a spinner instead of the previous numbers.
func (m *Mod) renderTesting() {
	for _, id := range []string{"node-test", "quick-test"} {
		node, ok := m.document.FindByID(id)
		if !ok {
			continue
		}
		switch {
		case m.testing:
			node.SetAttribute("class", "ghost testing")
			node.SetText("测试中")
		default:
			if id == "quick-test" {
				node.SetAttribute("class", "ghost")
				node.SetText("测试延迟")
			} else {
				node.SetAttribute("class", "ghost")
				node.SetText("测试全部延迟")
			}
		}
	}
}

func (m *Mod) pickNodeByID(group, id string) {
	state := m.store.Snapshot()
	name := ""
	for _, node := range state.Nodes {
		if node.ID == id {
			name = node.Name
			break
		}
	}
	if name == "" {
		return
	}
	if err := m.engine.SelectGroup(group, name); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.settings = m.store.Snapshot().Settings
	m.setStatus(group + " 已切换到 " + name)
}

func (m *Mod) deleteNodeByID(id string) {
	var node core.Node
	found := false
	for _, candidate := range m.store.Snapshot().Nodes {
		if candidate.ID == id {
			node, found = candidate, true
			break
		}
	}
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

// clearNodeDraft empties the import textarea.
func (m *Mod) clearNodeDraft() {
	m.draftNodes = ""
	m.resetInput("node-input-slot", "node-input", "粘贴分享链接，每行一个：ss:// trojan:// socks5:// http://")
}

// resetInput replaces a form control with a pristine clone of the hidden
// template. Writing text cannot reset a control whose live value is dirty, so
// the whole element is swapped instead.
func (m *Mod) resetInput(slotID, controlID, placeholder string) {
	slot, ok := m.document.FindByID(slotID)
	if !ok {
		return
	}
	templateID := "field-template"
	if controlID == "node-input" {
		templateID = "node-input-template"
	}
	template, ok := m.document.FindByID(templateID)
	if !ok {
		return
	}
	fresh := template.Clone()
	fresh.SetAttribute("id", controlID)
	fresh.SetAttribute("placeholder", placeholder)
	slot.Clear()
	slot.Append(fresh)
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
		m.setStatus("没有可导入的分享链接")
		return
	}
	if err := m.store.Update(func(state *core.State) error {
		state.Nodes = append(state.Nodes, nodes...)
		return nil
	}); err != nil {
		m.setStatus("导入失败：" + err.Error())
		return
	}
	m.clearNodeDraft()
	if err := m.engine.Apply(); err != nil {
		m.setStatus("导入后应用失败：" + err.Error())
		return
	}
	message := fmt.Sprintf("已导入 %d 个节点", len(nodes))
	if failures > 0 {
		message += fmt.Sprintf("，%d 行无法解析", failures)
	}
	m.setStatus(message)
}

func (m *Mod) addSubscription() {
	url := strings.TrimSpace(m.draftSubURL)
	if url == "" {
		m.setStatus("请填写订阅地址")
		return
	}
	// The label starts as the file name in the URL and switches to the one the
	// server reports once the first download finishes; a subscription has no
	// separate name field any more.
	sub := core.Subscription{Name: core.SubscriptionName(url), URL: url, Enabled: true, Interval: 24}
	if _, err := m.store.AddSubscription(sub); err != nil {
		m.setStatus("添加订阅失败：" + err.Error())
		return
	}
	m.draftSubURL = ""
	m.resetInput("sub-url-slot", "sub-url", "订阅地址 https://example.com/sub")
	m.setStatus("订阅已添加，正在拉取…")
	state := m.store.Snapshot()
	if len(state.Subscriptions) > 0 {
		m.startRefresh(state.Subscriptions[len(state.Subscriptions)-1])
	}
}

func (m *Mod) refreshAll() {
	state := m.store.Snapshot()
	if len(state.Subscriptions) == 0 {
		m.setStatus("还没有订阅")
		return
	}
	for _, sub := range state.Subscriptions {
		m.startRefresh(sub)
	}
	m.setStatus(fmt.Sprintf("正在更新 %d 个订阅…", len(state.Subscriptions)))
}

func (m *Mod) refreshSubscription(index int) {
	state := m.store.Snapshot()
	if index < 0 || index >= len(state.Subscriptions) {
		return
	}
	sub := state.Subscriptions[index]
	m.startRefresh(sub)
	m.setStatus("正在更新订阅 " + subDisplayName(sub) + "…")
}

// refreshedSubscription returns the stored subscription after a refresh, so the
// status message reports the label the download gave it rather than the one the
// card had before.
func refreshedSubscription(store *core.Store, id string, fallback core.Subscription) core.Subscription {
	for _, sub := range store.Snapshot().Subscriptions {
		if sub.ID == id {
			return sub
		}
	}
	return fallback
}

// startRefresh runs one subscription download off the render loop.
func (m *Mod) startRefresh(sub core.Subscription) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		nodes, err := m.engine.RefreshSubscription(ctx, sub.ID)
		select {
		case m.fetchResults <- fetchResult{name: subDisplayName(refreshedSubscription(m.store, sub.ID, sub)), nodes: len(nodes), err: err}:
		default:
		}
	}()
}

func (m *Mod) deleteSubscription(index int) {
	state := m.store.Snapshot()
	if index < 0 || index >= len(state.Subscriptions) {
		return
	}
	sub := state.Subscriptions[index]
	if err := m.store.DeleteSubscription(sub.ID); err != nil {
		m.setStatus(err.Error())
		return
	}
	if err := m.engine.Apply(); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.setStatus("已删除订阅 " + sub.Name)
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
}

func (m *Mod) saveSettings() {
	settings := m.settings
	if port, err := strconv.Atoi(strings.TrimSpace(m.setPort)); err == nil && port > 0 && port < 65536 {
		settings.MixedPort = port
	}
	settings.Controller = strings.TrimSpace(m.setControl)
	if settings.Controller == "" {
		settings.Controller = core.DefaultSettings().Controller
	}
	settings.Secret = strings.TrimSpace(m.setSecret)
	if level := strings.TrimSpace(m.setLog); level != "" {
		settings.LogLevel = level
	}
	if url := strings.TrimSpace(m.setTestURL); url != "" {
		settings.TestURL = url
	}
	if timeout, err := strconv.Atoi(strings.TrimSpace(m.setTimeout)); err == nil && timeout > 0 {
		settings.TestTimeout = timeout
	}
	settings.AllowLan = m.setAllowLan
	settings.IPv6 = m.setIPv6
	settings.UnifiedDelay = m.setUnified
	settings.CoreBinary = strings.TrimSpace(m.setCore)
	applyErr := m.engine.ApplySettings(settings)
	m.settings = settings
	m.applySettingsDraft(settings)
	if applyErr != nil {
		// The values are saved, so the form has to show them; only the
		// application failed (a missing binary, a busy port).
		m.redetectCore()
		m.renderSettingsForm()
		m.setStatus("设置已保存，但内核未能应用：" + applyErr.Error())
		return
	}
	m.renderCoreVersion()
	m.renderSettingsForm()
	m.setStatus("设置已保存并应用")
}

// setStatus writes the message to the visible status labels.
func (m *Mod) setStatus(text string) {
	for _, id := range []string{"sub-status", "set-status", "node-status", "rule-status"} {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(text)
		}
	}
}

// renderAll redraws every dynamic region.
func (m *Mod) renderAll() {
	m.renderModePills()
	m.renderSwitches()
	m.renderNodeList()
	m.renderQuickList()
	m.renderSubscriptionList()
	m.renderCounters()
}

func (m *Mod) renderModePills() {
	state := m.store.Snapshot()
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
		if entry.mode == state.Settings.Mode {
			class = "pill active"
		}
		node.SetAttribute("class", class)
	}
}

func (m *Mod) renderSwitches() {
	state := m.store.Snapshot()
	m.settings = state.Settings
	m.renderSwitch("toggle-sysproxy", state.Settings.SystemProxy)
	m.renderSwitch("toggle-tun", state.Settings.Tun)
	m.renderSwitch("set-lan", m.setAllowLan)
	m.renderSwitch("set-ipv6", m.setIPv6)
	m.renderSwitch("set-unified", m.setUnified)
}

func (m *Mod) renderSwitch(id string, on bool) {
	node, ok := m.document.FindByID(id)
	if !ok {
		return
	}
	class := "switch"
	if on {
		class = "switch on"
	}
	node.SetAttribute("class", class)
}

func (m *Mod) renderSettingsForm() {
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
	set("set-core", m.setCore)
	m.renderSwitch("set-lan", m.setAllowLan)
	m.renderSwitch("set-ipv6", m.setIPv6)
	m.renderSwitch("set-unified", m.setUnified)
	m.renderTrafficSwitch()
}

// installCore starts the automatic download of a core build for this platform.
// It runs in the background: Update polls the installer and renders progress.
func (m *Mod) installCore() {
	if m.installing {
		return
	}
	installer := m.engine.Installer()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	if !installer.Start(ctx) {
		cancel()
		return
	}
	m.installing = true
	m.setStatus("正在下载 mihomo 内核…")
	go func() {
		defer cancel()
		err := installer.Wait(ctx)
		select {
		case m.installResults <- installResult{err: err}:
		default:
		}
	}()
	m.renderCoreInstall()
}

// finishInstall applies the freshly installed core.
func (m *Mod) finishInstall(result installResult) {
	m.installing = false
	if result.err != nil {
		m.setStatus("内核安装失败：" + result.err.Error())
		m.renderCoreInstall()
		return
	}
	if state := m.engine.Installer().Status(); state.Failed {
		m.setStatus("内核安装失败：" + state.Message)
		m.renderCoreInstall()
		return
	}
	if version, err := m.engine.DetectVersion(); err == nil {
		m.coreVersion = version
	}
	m.renderCoreVersion()
	if err := m.engine.Apply(); err != nil {
		m.setStatus("内核已安装，但启动失败：" + err.Error())
		m.renderCoreInstall()
		return
	}
	if state := m.engine.Installer().Status(); state.Reused {
		m.setStatus("内核 " + state.Version + " 已存在，未重复下载")
	} else {
		m.setStatus("内核已安装并启动")
	}
	m.refreshStatus()
	m.renderCoreInstall()
}

// renderCoreInstall paints the download banner, the progress bar and the
// install button state.
func (m *Mod) renderCoreInstall() {
	state := m.engine.Installer().Status()
	visible := m.installing || state.Failed
	if node, ok := m.document.FindByID("core-progress-box"); ok {
		node.SetHidden(!visible)
	}
	if node, ok := m.document.FindByID("core-progress-text"); ok {
		text := state.Stage
		if state.Message != "" {
			text = state.Stage + "：" + state.Message
		}
		node.SetText(text)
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
		case m.installing:
			node.SetText("正在下载 mihomo 内核 " + platformLabel() + "：" + progressText(state))
		case state.Failed:
			node.SetText("内核安装失败：" + state.Message)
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
		case m.installing:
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

// updateLogCounters writes the totals of each source.
func (m *Mod) updateLogCounters(shown int) {
	node, ok := m.document.FindByID("log-count")
	if !ok {
		return
	}
	node.SetText(fmt.Sprintf("%d 条日志 · 内核 %d · GUI %d", shown,
		len(m.engine.Logs().Lines("core")), len(m.engine.Logs().Lines("gui"))))
}

// refreshLogs redraws the pane when the log view is open and something new
// arrived, so the window does not rebuild the text node on every tick.
func (m *Mod) refreshLogs() {
	if m.currentView != "logs" {
		return
	}
	count := len(m.engine.Logs().Lines(m.logSource))
	if count == m.logSeen {
		return
	}
	m.logSeen = count
	m.renderLogs()
}

// renderLogs redraws the log pane. The whole pane is one text node, which keeps
// a thousand lines cheap to update every second.
func (m *Mod) renderLogs() {
	list, ok := m.document.FindByID("log-list")
	if !ok {
		return
	}
	entries := m.engine.Logs().Lines(m.logSource)
	// The counters are refreshed even when the pane is empty, otherwise a clear
	// would leave the old totals on screen.
	m.updateLogCounters(len(entries))
	if len(entries) == 0 {
		list.SetText("")
		if node, ok := m.document.FindByID("log-hint"); ok {
			node.SetText("暂无日志：内核日志来自 RESTful /logs 事件流")
		}
		return
	}
	// Only the tail fits on screen; older lines stay in the store.
	const visible = 400
	start := 0
	if len(entries) > visible {
		start = len(entries) - visible
	}
	var builder strings.Builder
	for index := start; index < len(entries); index++ {
		entry := entries[index]
		builder.WriteString(entry.Line())
		builder.WriteString("\n")
	}
	list.SetText(builder.String())
	if node, ok := m.document.FindByID("log-hint"); ok {
		switch m.logSource {
		case "core":
			node.SetText("内核日志：RESTful /logs 事件流，同时写入 mihomo.log")
		case "gui":
			node.SetText("GUI 日志：" + m.engine.Logs().Path())
		default:
			node.SetText("内核日志来自 RESTful /logs 事件流")
		}
	}
	if node, ok := m.document.FindByID("log-path"); ok {
		node.SetText(m.engine.Logs().Path())
	}
	for _, entry := range []struct{ id, value string }{
		{"log-src-all", "all"}, {"log-src-core", "core"}, {"log-src-gui", "gui"},
	} {
		node, ok := m.document.FindByID(entry.id)
		if !ok {
			continue
		}
		class := "pill"
		if entry.value == m.logSource {
			class = "pill active"
		}
		node.SetAttribute("class", class)
	}
}

// renderTrafficSwitch paints the settings switch from the engine state.
func (m *Mod) renderTrafficSwitch() {
	m.renderSwitch("set-record-traffic", m.engine.TrafficEnabled())
}

// refreshTraffic repaints the traffic page roughly once a second while it is
// open, and only when the recorded content actually changed.
func (m *Mod) refreshTraffic() {
	if m.currentView != "traffic" {
		return
	}
	if time.Since(m.trafficTick) < 900*time.Millisecond {
		return
	}
	m.trafficTick = time.Now()
	stats := m.engine.Traffic()
	var finger strings.Builder
	for _, conn := range stats.Active {
		fmt.Fprintf(&finger, "%s:%d:%d:%d:%d;", conn.ID, conn.Upload, conn.Download, conn.UploadRate, conn.DownloadRate)
	}
	for _, conn := range stats.History {
		fmt.Fprintf(&finger, "%s;", conn.ID)
	}
	fmt.Fprintf(&finger, "|%d|%d|%d|%d", stats.UploadRate, stats.DownloadRate, stats.UploadTotal, stats.DownloadTotal)
	if finger.String() == m.trafficSeen {
		return
	}
	m.trafficSeen = finger.String()
	m.renderTraffic()
}

// renderTraffic redraws live and closed connections in one newest-first table.
// Active rows stay on top; closing a connection moves its row into history.
func (m *Mod) renderTraffic() {
	stats := m.engine.Traffic()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	set("traffic-up-rate", formatBytes(stats.UploadRate)+"/s")
	set("traffic-down-rate", formatBytes(stats.DownloadRate)+"/s")
	set("traffic-up-total", formatBytes(stats.UploadTotal))
	set("traffic-down-total", formatBytes(stats.DownloadTotal))
	set("traffic-count", fmt.Sprintf("实时 %d 条 · 历史 %d 条（各最多 500 条）", len(stats.Active), len(stats.History)))
	if !m.engine.TrafficEnabled() {
		set("traffic-hint", "网络记录已在设置中关闭，开启后开始记录")
	} else {
		set("traffic-hint", "历史保存在内存中，重启后清空；可在设置中关闭记录")
	}
	m.renderTrafficSwitch()
	for _, entry := range []struct{ id, field, label string }{
		{"traffic-sort-upload", "upload", "上传"},
		{"traffic-sort-download", "download", "下载"},
	} {
		if node, found := m.document.FindByID(entry.id); found {
			label, class := entry.label+" ↕", ""
			if m.trafficSort == entry.field {
				label, class = entry.label+" ↓", "active"
				if m.trafficAscending {
					label = entry.label + " ↑"
				}
			}
			node.SetText(label)
			node.SetAttribute("class", class)
		}
	}
	list, ok := m.document.FindByID("traffic-list")
	if !ok {
		return
	}
	list.Clear()
	write := func(conn core.ConnectionRecord) {
		item := m.templates["traffic-row-template"].Clone()
		item.RemoveAttribute("id")
		setCell := func(id, text string) {
			if cell, found := item.FindByID(id); found {
				cell.RemoveAttribute("id")
				cell.SetText(text)
				cell.SetAttribute("title", text)
			}
		}
		state, _ := item.FindByID("traffic-state")
		state.RemoveAttribute("id")
		if conn.Closed {
			item.SetAttribute("class", "closed")
			state.SetText("已结束")
			state.SetAttribute("title", "结束于 "+conn.End.Format("15:04:05"))
		} else {
			state.SetText("活动")
			state.SetAttribute("class", "live")
		}
		setCell("traffic-host", conn.Address)
		setCell("traffic-chain", strings.Join(conn.Chains, " → "))
		setCell("traffic-rule", conn.Rule)
		setCell("traffic-upload", formatBytes(conn.UploadRate)+"/s")
		setCell("traffic-download", formatBytes(conn.DownloadRate)+"/s")
		setCell("traffic-start", conn.Start.Format("15:04:05"))
		list.Append(item)
	}
	connections := append(append([]core.ConnectionRecord(nil), stats.Active...), stats.History...)
	if m.trafficSort != "" {
		sort.SliceStable(connections, func(i, j int) bool {
			left, right := connections[i].UploadRate, connections[j].UploadRate
			if m.trafficSort == "download" {
				left, right = connections[i].DownloadRate, connections[j].DownloadRate
			}
			if left == right {
				return connections[i].Start.After(connections[j].Start)
			}
			if m.trafficAscending {
				return left < right
			}
			return left > right
		})
	}
	for _, conn := range connections {
		write(conn)
	}
	if len(stats.Active)+len(stats.History) == 0 {
		if node, found := m.document.FindByID("traffic-hint"); found {
			node.SetText("暂无网络记录；历史保存在内存中，可在设置中关闭记录")
		}
	}
}

// renderCoreVersion writes the engine label in the sidebar.
func (m *Mod) renderCoreVersion() {
	version := m.coreVersion
	if live := m.engine.RuntimeVersion(); live != "" {
		version = live
	}
	if node, ok := m.document.FindByID("core-version"); ok {
		node.SetText(core.Banner(version))
	}
}

// redetectCore re-reads the version banner from the configured binary.
func (m *Mod) redetectCore() {
	version, err := m.engine.DetectVersion()
	if err != nil {
		m.coreVersion = ""
		m.renderCoreVersion()
		m.setStatus(err.Error())
		return
	}
	m.coreVersion = version
	m.renderCoreVersion()
	m.setStatus("已检测到 mihomo 内核 " + version)
}

func (m *Mod) renderCounters() {
	state := m.store.Snapshot()
	if node, ok := m.document.FindByID("node-count"); ok {
		node.SetText(fmt.Sprintf("%d 个节点", len(state.Nodes)))
	}
	if node, ok := m.document.FindByID("sub-count"); ok {
		node.SetText(fmt.Sprintf("%d 个订阅", len(state.Subscriptions)))
	}
}

// nodeGroup is one collapsible bucket in the node management page.
type nodeGroup struct {
	Label    string
	Selector string
	Nodes    []core.Node
}

// groupNodes buckets the nodes the way the subscription itself organises them:
// one group per proxy-group the subscription shipped, in its own order, with the
// members in the order the group lists them. A node can legitimately appear in
// several groups, because a provider usually puts every node into each selector.
// Anything the groups do not mention, plus every manual import, lands in a
// trailing 「未分组」 bucket so nothing is ever hidden.
func (m *Mod) groupNodes(state core.State) []nodeGroup {
	byName := make(map[string]core.Node, len(state.Nodes))
	for _, node := range state.Nodes {
		byName[node.Name] = node
	}
	groups := make([]nodeGroup, 0, len(state.Subscriptions)+1)
	mentioned := make(map[string]bool, len(state.Nodes))
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for _, group := range sub.Groups {
			nodes := make([]core.Node, 0, len(group.Proxies))
			for _, member := range group.Proxies {
				node, ok := byName[member]
				if !ok {
					// Built-ins such as DIRECT or a reference to another group.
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
	rest := make([]core.Node, 0, len(state.Nodes))
	for _, node := range state.Nodes {
		if !mentioned[node.Name] {
			rest = append(rest, node)
		}
	}
	if len(rest) > 0 {
		groups = append(groups, nodeGroup{Label: "未分组", Selector: core.GroupName, Nodes: rest})
	}
	return groups
}

// subDisplayName is the label a subscription shows: the downloaded file name,
// falling back to the name derived from the URL. A long URL never stands in for
// a label.
func subDisplayName(sub core.Subscription) string {
	if name := strings.TrimSpace(sub.Name); name != "" {
		return name
	}
	if name := core.SubscriptionName(sub.URL); name != "" {
		return name
	}
	return "订阅"
}

func (m *Mod) renderNodeList() {
	list, ok := m.lists["node-list"]
	if !ok {
		return
	}
	container, hasGroups := m.lists["node-groups"]
	if !hasGroups {
		return
	}
	state := m.store.Snapshot()
	active := m.activeGroups(state.Settings)
	list.Clear()
	container.Clear()
	m.delayCells = m.delayCells[:0]
	if len(state.Nodes) == 0 {
		// An empty list keeps the flat grid so the placeholder is centred in the
		// page rather than inside a group.
		list.SetHidden(false)
		list.Append(m.messageRow("还没有节点，先导入分享链接或添加订阅"))
		return
	}
	list.SetHidden(true)
	for _, group := range m.groupNodes(state) {
		container.Append(m.groupSection(group, active))
	}
	if m.testing {
		m.paintTestingCells()
	}
}

// groupSection renders one collapsible group: a header button and the grid of
// its cards. A collapsed group keeps its header so it can be reopened.
func (m *Mod) groupSection(group nodeGroup, active map[string]string) module.HTMLNode {
	section := m.templates["group-template"].Clone()
	section.RemoveAttribute("id")
	kind := "node-group"
	if m.collapsed[group.Label] {
		kind = "node-group collapsed"
	}
	section.SetAttribute("class", kind)
	head, _ := section.FindByID("group-toggle")
	caret, _ := section.FindByID("group-caret")
	name, _ := section.FindByID("group-name")
	count, _ := section.FindByID("group-count")
	grid, _ := section.FindByID("group-grid")
	head.SetAttribute("id", "group-toggle-"+groupSlug(group.Label))
	head.SetAttribute("title", "展开或折叠 "+group.Label)
	caretIcon := "icons/caret-down.svg"
	if m.collapsed[group.Label] {
		caretIcon = "icons/caret-right.svg"
	}
	caret.SetAttribute("src", caretIcon)
	name.SetText(group.Label)
	count.SetText(strconv.Itoa(len(group.Nodes)) + " 个")
	for _, node := range group.Nodes {
		item := m.nodeRow(node, group.Selector, active[group.Selector])
		grid.Append(item.root)
		m.delayCells = append(m.delayCells, item.delay)
	}
	if m.collapsed[group.Label] {
		grid.SetHidden(true)
	}
	// head keeps its generated id: it is the click target. The remaining nodes
	// must drop the template ids, or FindByID becomes ambiguous.
	releaseIDs(caret, name, count, grid)
	return section
}

// groupSlug turns a label into a DOM-id-safe key that stays readable: letters,
// digits and CJK text are kept, and any other run collapses into one dash.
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
		return "group"
	}
	return slug
}

// toggleGroup folds or unfolds one group.
func (m *Mod) toggleGroup(slug string) {
	for _, group := range m.groupNodes(m.store.Snapshot()) {
		if groupSlug(group.Label) != slug {
			continue
		}
		m.collapsed[group.Label] = !m.collapsed[group.Label]
		if !m.collapsed[group.Label] {
			delete(m.collapsed, group.Label)
		}
		m.renderNodeList()
		return
	}
}

// collapseAll folds every group away.
func (m *Mod) collapseAll() {
	for _, group := range m.groupNodes(m.store.Snapshot()) {
		m.collapsed[group.Label] = true
	}
	m.renderNodeList()
}

// expandAll reopens every group.
func (m *Mod) expandAll() {
	m.collapsed = make(map[string]bool)
	m.renderNodeList()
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
	return active
}

func (m *Mod) activeNode() string {
	return m.activeGroups(m.store.Snapshot().Settings)[core.GroupName]
}

func (m *Mod) activeGroupNode(group string) string {
	state := m.store.Snapshot()
	selector := core.GroupName
	for _, candidate := range m.groupNodes(state) {
		if candidate.Label == group {
			selector = candidate.Selector
			break
		}
	}
	return m.activeGroups(state.Settings)[selector]
}

func (m *Mod) renderQuickList() {
	list, ok := m.lists["quick-list"]
	if !ok {
		return
	}
	state := m.store.Snapshot()
	active := m.activeGroups(state.Settings)
	groups := m.groupNodes(state)
	selected := -1
	for index := range groups {
		if groups[index].Label == m.quickGroup {
			selected = index
			break
		}
	}
	if selected < 0 && len(groups) > 0 {
		selected = 0
		m.quickGroup = groups[0].Label
	}
	if selector, found := m.document.FindByID("quick-group"); found {
		selector.Clear()
		for index, group := range groups {
			option := m.templates["quick-group-option-template"].Clone()
			option.RemoveAttribute("id")
			option.SetAttribute("value", strconv.Itoa(index))
			option.SetText(fmt.Sprintf("%s（%d）", group.Label, len(group.Nodes)))
			selector.Append(option)
		}
		selector.SetSelectedIndex(selected)
	}
	list.Clear()
	if len(state.Nodes) == 0 {
		list.Append(m.messageRow("添加节点后在这里快速切换"))
		return
	}
	if selected < 0 {
		return
	}
	for _, node := range groups[selected].Nodes {
		item := m.quickRow(node, groups[selected].Selector, active[groups[selected].Selector])
		list.Append(item.root)
	}
}

func (m *Mod) renderSubscriptionList() {
	list, ok := m.lists["sub-list"]
	if !ok {
		return
	}
	state := m.store.Snapshot()
	list.Clear()
	if len(state.Subscriptions) == 0 {
		list.Append(m.subMessageRow("还没有订阅，粘贴订阅地址即可添加"))
		return
	}
	for index, sub := range state.Subscriptions {
		item := m.subscriptionRow(index, sub)
		list.Append(item.root)
	}
}

// releaseIDs clears the template ids a clone inherited. Rows repeat in the
// document, so leaving the ids in place would make FindByID ambiguous.
func releaseIDs(nodes ...module.HTMLNode) {
	for _, node := range nodes {
		node.RemoveAttribute("id")
	}
}

// subMessageRow renders a placeholder in the subscription grid.
func (m *Mod) subMessageRow(text string) module.HTMLNode {
	item := m.templates["sub-template"].Clone()
	item.RemoveAttribute("id")
	item.SetAttribute("class", "sub-card")
	for _, id := range []string{"row-state", "row-count", "row-url", "row-refresh", "row-delete"} {
		if node, found := item.FindByID(id); found {
			node.SetHidden(true)
		}
	}
	name, _ := item.FindByID("row-name")
	name.SetText(text)
	url, _ := item.FindByID("row-url")
	state, _ := item.FindByID("row-state")
	count, _ := item.FindByID("row-count")
	pick, _ := item.FindByID("row-refresh")
	del, _ := item.FindByID("row-delete")
	releaseIDs(item, name, url, state, count, pick, del)
	return item
}

// messageRow renders a single-line placeholder using the node row template.
func (m *Mod) messageRow(text string) module.HTMLNode {
	item := m.templates["row-template"].Clone()
	for _, id := range []string{"row-dot", "row-type", "row-delay", "row-select", "row-delete"} {
		if node, found := item.FindByID(id); found {
			node.SetHidden(true)
		}
	}
	name, _ := item.FindByID("row-name")
	name.SetText(text)
	dot, _ := item.FindByID("row-dot")
	kind, _ := item.FindByID("row-type")
	delay, _ := item.FindByID("row-delay")
	del, _ := item.FindByID("row-delete")
	releaseIDs(item, dot, kind, delay, name, del)
	return item
}

func (m *Mod) nodeRow(node core.Node, group, active string) row {
	item := row{root: m.templates["row-template"].Clone()}
	item.pick, _ = item.root.FindByID("row-pick")
	item.name, _ = item.root.FindByID("row-name")
	item.kind, _ = item.root.FindByID("row-type")
	item.delay, _ = item.root.FindByID("row-delay")
	item.dot, _ = item.root.FindByID("row-dot")
	item.del, _ = item.root.FindByID("row-delete")
	item.name.SetText(node.Name)
	item.kind.SetText(strings.ToUpper(node.Type))
	item.delay.SetText(delayText(node.Delay))
	item.delay.SetAttribute("class", delayClass(node.Delay))
	class := "node-card clickable"
	if node.Name == active {
		class = "node-card clickable active"
		item.dot.SetAttribute("class", "dot on")
	}
	item.root.RemoveAttribute("id")
	// item.root is the wrapper that also holds the delete button; the card
	// styling belongs to the button itself.
	item.root.SetAttribute("class", class)
	item.pick.SetAttribute("id", "pick-"+group+"|"+node.ID)
	item.pick.SetAttribute("title", "点击将 "+group+" 切换到 "+node.Name)
	item.del.SetAttribute("id", "delnode-"+node.ID)
	releaseIDs(item.name, item.kind, item.delay, item.dot)
	return item
}

// quickRow renders the same card as the node list, so the overview preview and
// the management page stay visually identical.
func (m *Mod) quickRow(node core.Node, group, active string) row {
	item := row{root: m.templates["quick-template"].Clone()}
	item.pick, _ = item.root.FindByID("row-pick")
	item.name, _ = item.root.FindByID("row-name")
	item.kind, _ = item.root.FindByID("row-type")
	item.delay, _ = item.root.FindByID("row-delay")
	item.dot, _ = item.root.FindByID("row-dot")
	item.name.SetText(node.Name)
	item.kind.SetText(strings.ToUpper(node.Type))
	item.delay.SetText(delayText(node.Delay))
	item.delay.SetAttribute("class", delayClass(node.Delay))
	class := "node-card clickable"
	if node.Name == active {
		class = "node-card clickable active"
		item.dot.SetAttribute("class", "dot on")
	}
	item.root.RemoveAttribute("id")
	item.root.SetAttribute("class", class)
	item.pick.SetAttribute("id", "quick-"+group+"|"+node.ID)
	item.pick.SetAttribute("title", "点击将 "+group+" 切换到 "+node.Name)
	releaseIDs(item.name, item.kind, item.delay, item.dot)
	return item
}

func (m *Mod) subscriptionRow(index int, sub core.Subscription) row {
	item := row{root: m.templates["sub-template"].Clone()}
	item.name, _ = item.root.FindByID("row-name")
	item.count, _ = item.root.FindByID("row-count")
	item.state, _ = item.root.FindByID("row-state")
	item.pick, _ = item.root.FindByID("row-refresh")
	item.del, _ = item.root.FindByID("row-delete")
	item.url, _ = item.root.FindByID("row-url")
	item.name.SetText(subDisplayName(sub))
	item.url.SetText(subscriptionPlan(sub))
	// The groups are worth showing: nodes may dial through them, and a
	// subscription that ships them is only usable while they survive.
	summary := strconv.Itoa(sub.NodeCount) + " 节点"
	if len(sub.Groups) > 0 {
		summary += fmt.Sprintf(" · %d 组", len(sub.Groups))
	}
	item.count.SetText(summary)
	class := "sub-card"
	switch {
	case sub.LastError != "":
		item.state.SetText("失败")
		item.state.SetAttribute("class", "tag fail")
		item.root.SetAttribute("title", sub.LastError)
		class = "sub-card failed"
	case sub.UpdatedAt.IsZero():
		item.state.SetText("待更新")
	default:
		item.state.SetText(timeAgo(sub.UpdatedAt))
	}
	// The subscription the active node comes from is the one in use; mark it
	// the same way the node list marks the active node.
	if m.activeSubscriptionID() == sub.ID {
		class = "sub-card active"
	}
	item.root.SetAttribute("class", class)
	item.root.RemoveAttribute("id")
	releaseIDs(item.name, item.count, item.state, item.url)
	item.pick.SetAttribute("id", "sub-refresh-"+strconv.Itoa(index))
	item.del.SetAttribute("id", "sub-del-"+strconv.Itoa(index))
	return item
}

// activeSubscriptionID finds the subscription whose node is currently
// selected, so its card can be highlighted as the one in use.
func (m *Mod) activeSubscriptionID() string {
	name := m.activeNode()
	if name == "" {
		return ""
	}
	for _, node := range m.store.Snapshot().Nodes {
		if node.Name == name {
			return node.SubID
		}
	}
	return ""
}

// timeAgo renders a refresh stamp as one of three relative labels:
// "XX 秒前", "XXX 小时前", "XXX 天前" — nothing else.
func timeAgo(stamp time.Time) string {
	elapsed := time.Since(stamp)
	switch {
	case elapsed < time.Minute:
		return strconv.Itoa(int(elapsed.Seconds())) + " 秒前"
	case elapsed < time.Hour:
		return strconv.Itoa(int(elapsed.Minutes())) + " 分钟前"
	case elapsed < 24*time.Hour:
		return strconv.Itoa(int(elapsed.Hours())) + " 小时前"
	default:
		return strconv.Itoa(int(elapsed.Hours()/24)) + " 天前"
	}
}

// subscriptionPlan describes the plan the server reported in its
// Subscription-Userinfo header: how much of the quota is used and when the
// plan expires. A server that says nothing gets a neutral label.
func subscriptionPlan(sub core.Subscription) string {
	used := "—"
	if sub.TrafficTotal > 0 {
		used = fmt.Sprintf("%s / %s", formatBytes(sub.Upload+sub.Download), formatBytes(sub.TrafficTotal))
	} else if sub.Upload+sub.Download > 0 {
		used = "已用 " + formatBytes(sub.Upload+sub.Download)
	}
	expiry := "—"
	if !sub.ExpireAt.IsZero() {
		if sub.ExpireAt.Before(time.Now()) {
			expiry = "已过期"
		} else {
			expiry = sub.ExpireAt.Format("2006-01-02")
		}
	}
	return "套餐流量 " + used + " · 到期 " + expiry
}

func delayText(delay int) string {
	switch {
	case delay == 0:
		return "-"
	case delay < 0:
		return "超时"
	default:
		return strconv.Itoa(delay) + " ms"
	}
}

func delayClass(delay int) string {
	switch {
	case delay < 0:
		return "delay dead"
	case delay == 0:
		return "delay"
	case delay < 200:
		return "delay fast"
	case delay < 500:
		return "delay"
	default:
		return "delay slow"
	}
}

// refreshStatus updates live counters from the running core.
func (m *Mod) refreshStatus() {
	status := m.engine.Snapshot()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	set("up-rate", formatBytes(status.UploadRate)+"/s")
	set("down-rate", formatBytes(status.DownloadRate)+"/s")
	set("conn-count", strconv.Itoa(status.Connections))
	// The memory figure is the resident size of the mihomo process, not of the
	// GUI, so an unknown value is shown as a dash instead of a misleading 0.
	if status.Memory > 0 {
		set("mem-value", formatBytes(int64(status.Memory)))
	} else if status.Running {
		set("mem-value", "…")
	} else {
		set("mem-value", "-")
	}
	set("total-traffic", "↑ "+formatBytes(status.UploadTotal)+" · ↓ "+formatBytes(status.DownloadTotal))
	dotClass, text := "dot", "未启动"
	switch {
	case m.installing:
		dotClass, text = "dot warn", "安装内核中"
	case status.Error != "":
		dotClass, text = "dot warn", "内核异常"
	case status.Running:
		dotClass, text = "dot on", "运行中"
	}
	if node, ok := m.document.FindByID("status-dot"); ok {
		node.SetAttribute("class", dotClass)
	}
	set("status-text", text)
	if status.Error == "" {
		set("tun-hint", "需要管理员权限")
	}
	if status.Error != "" {
		set("sysproxy-hint", status.Error)
	} else {
		set("sysproxy-hint", "混合端口 "+strconv.Itoa(status.MixedPort))
	}
	m.renderCoreVersion()
	switch {
	case status.Error != "":
		set("core-hint", status.Error)
	case status.Running:
		hint := "内核进程 " + status.Binary
		if status.Version != "" {
			hint += " · " + status.Version
		}
		set("core-hint", hint)
	case status.Binary != "":
		set("core-hint", "内核未运行："+status.Binary)
	default:
		set("core-hint", "未找到 mihomo 可执行文件，请在下方指定路径")
	}
	if active := m.activeGroupNode(m.quickGroup); active != "" {
		set("active-proxy", active)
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
			option.SetText(entry.Name + " " + entry.Hint)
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
	state := m.store.Snapshot()
	options := []rulePolicy{
		{Name: "DIRECT", Hint: "直连 不经代理"},
		{Name: "REJECT", Hint: "拒绝 断开连接"},
		{Name: core.GroupName, Hint: "GClash 主分组"},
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
			hint := group.Type
			if hint == "" {
				hint = "代理组"
			}
			options = append(options, rulePolicy{Name: group.Name, Hint: hint})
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
	state := m.store.Snapshot()
	rules := append([]string(nil), state.Settings.ExtraRules...)
	rules = append(rules, draft)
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
	state := m.store.Snapshot()
	if index < 0 || index >= len(state.Settings.ExtraRules) {
		return
	}
	rules := append([]string(nil), state.Settings.ExtraRules...)
	rules = append(rules[:index], rules[index+1:]...)
	if err := m.engine.SetExtraRules(rules); err != nil {
		m.setStatus("删除规则失败：" + err.Error())
		return
	}
	m.setStatus("已删除规则")
	m.renderRuleViews()
}

func (m *Mod) setDialogStatus(text string) {
	if node, ok := m.document.FindByID("rule-dialog-status"); ok {
		node.SetText(text)
	}
}

// renderRuleViews paints the subscription-rules, extra-rules and core-rules
// sections of the rules page.
func (m *Mod) renderRuleViews() {
	state := m.store.Snapshot()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	// Subscription rules, grouped under the subscription that shipped them.
	var subLines strings.Builder
	count := 0
	for _, sub := range state.Subscriptions {
		rules := trimmedRuleLines(sub.Rules)
		if len(rules) == 0 {
			continue
		}
		fmt.Fprintf(&subLines, "【%s】%d 条\n", subDisplayName(sub), len(rules))
		for _, rule := range rules {
			subLines.WriteString(rule)
			subLines.WriteString("\n")
		}
		count += len(rules)
	}
	if count == 0 {
		set("sub-rules-view", "订阅文档的 rules 字段会自动应用；当前没有订阅自带规则")
	} else {
		set("sub-rules-view", subLines.String())
	}
	set("sub-rules-count", strconv.Itoa(count)+" 条")

	// Extra rules, one line each with its own delete button.
	var extraLines strings.Builder
	for index, rule := range trimmedRuleLines(state.Settings.ExtraRules) {
		fmt.Fprintf(&extraLines, "%d  %s  [删除:%d]\n", index+1, rule, index)
	}
	if len(state.Settings.ExtraRules) == 0 {
		set("extra-rules-list", "还没有新增规则")
	} else {
		set("extra-rules-list", extraLines.String())
	}
	if len(state.Settings.ExtraRules) == 0 {
		set("extra-rules-count", "0 条")
	} else {
		set("extra-rules-count", strconv.Itoa(len(state.Settings.ExtraRules))+" 条")
	}

	// Rules currently loaded by the running core.
	coreRules := m.engine.CoreRules()
	var coreLines strings.Builder
	for _, rule := range coreRules {
		fmt.Fprintf(&coreLines, "%s,%s,%s\n", rule.Type, rule.Payload, rule.Proxy)
	}
	if len(coreRules) == 0 {
		set("core-rules-view", "内核未运行或未加载规则")
	} else {
		set("core-rules-view", coreLines.String())
	}
	set("core-rules-count", strconv.Itoa(len(coreRules))+" 条")
}

func trimmedRuleLines(rules []string) []string {
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		out = append(out, rule)
	}
	return out
}

func formatBytes(value int64) string {
	if value <= 0 {
		return "0 B"
	}
	if value < 1024 {
		return strconv.FormatInt(value, 10) + " B"
	}
	units := []string{"KB", "MB", "GB", "TB"}
	scaled := float64(value)
	index := -1
	for scaled >= 1024 && index < len(units)-1 {
		scaled /= 1024
		index++
	}
	if index < 0 {
		index = 0
	}
	return strconv.FormatFloat(scaled, 'f', 1, 64) + " " + units[index]
}
