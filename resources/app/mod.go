// Package app implements the GClash desktop UI. It is an Onix UI module: the
// HTML page in app.html is the entire view, and this file wires DOM events to
// package core, which owns the mihomo child process.
package app

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"gclash/core"
	"gclash/internal/autostart"

	"github.com/onix-engine/onix/font"
	"github.com/onix-engine/onix/input"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene"
	onixtext "github.com/onix-engine/onix/text"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// row collects the DOM handles of one cloned list row.
type row struct {
	root  displayNode
	name  displayNode
	kind  displayNode
	delay displayNode
	dot   displayNode
	pick  displayNode
}

type subscriptionRefreshButton struct {
	button  displayNode
	icon    displayNode
	started time.Time
}

// Mod owns the UI state of one GClash window.
type Mod struct {
	store       *core.Store
	engine      *core.Engine
	ratePlot    ratePlot
	rateColumns []rateColumn
	appUpdate   appUpdate
	systemFont  *onixtext.Font

	document  displayNode
	templates map[string]displayNode
	lists     map[string]displayNode
	viewport  scene.ViewportSize

	// Drafts hold authored input values between HTML change events.
	draftSubURL     string
	draftRuleType   string
	draftRulePolicy string
	draftNodes      string
	nodeImportOpen  bool
	// ruleContentDraft holds the add-rule dialog's content input.
	ruleContentDraft string
	// ruleQuery is the rules page search box value, lower-cased on use.
	ruleQuery         string
	nodeQuery         string
	logQuery          string
	logLevelFilter    string
	trafficQuery      string
	nodeSort          string
	groupSort         map[string]string
	downloadMode      bool // Saved metric for the node list, sorting and batch tests.
	hideUnavailable   bool
	dnsName           string
	dnsType           string
	importDraft       string
	dnsResults        chan dnsResult
	ruleSourceURL     string
	ruleSourceResults chan ruleSourceResult
	// ruleTypeFilter is the rule kind selected in the type dropdown, "" for all.
	ruleTypeFilter string
	rules          ruleTable
	// Selection and menu indices refer to the entire filtered result.
	selectedRule int
	// ruleMenuRow is the rule index the open context menu acts on, -1 none.
	ruleMenuRow int
	// ruleMenuOpen is true while the rule context menu is visible.
	ruleMenuOpen bool
	// nodeGroups keeps scroll panes mounted across redraws and tracks their cards.
	nodeGroups map[string]*renderedNodeGroup
	// nodeMenuID is the node the open context menu acts on, "" for none.
	nodeMenuID string

	settings     core.Settings
	setPort      string
	setControl   string
	setSecret    string
	setLog       string
	setTestURL   string
	setTimeout   string
	setCore      string
	setAllowLan  bool
	setIPv6      bool
	setUnified   bool
	networkDraft networkSettingsDraft
	tunResult    chan error
	tunProgress  string
	wakeTun      func()

	coreVersion string
	// installing is set while the core is being downloaded; Update polls the
	// installer so the progress bar keeps moving without blocking a frame.
	installing bool

	// currentView is the visible page, used to skip work for hidden views.
	currentView string
	// overviewGroup is the preferred group in rule mode.
	overviewGroup    string
	overviewSelector core.CoreProxy
	overviewCards    cardGrid
	// logSource filters the log view: "all", "core" or "gui".
	logSource           string
	logSeen             uint64
	logPaused           bool
	trafficPaused       bool
	trafficStatusFilter string

	trafficTable trafficTable
	trafficTick  time.Time
	// trafficSort is "", "upload" or "download"; descending toggles ascending.
	trafficSort      string
	trafficAscending bool

	testing         bool
	testingDownload bool // A single overview measurement can differ from downloadMode.
	testGroupID     string
	testStatus      string
	testNodes       map[string]string
	testCancel      context.CancelFunc
	testDone        chan struct{}
	testSeen        int
	lastTestTick    time.Time
	// collapsed records which node groups the user folded away. The key is the
	// group label, so a collapse survives a redraw.
	collapsed map[string]bool

	mu             sync.Mutex
	lastTick       time.Time
	lastAutoUpdate time.Time

	// fetchResults carries background subscription refreshes back to Update,
	// so network work never blocks the render loop.
	fetchResults               chan fetchResult
	subscriptionRefreshButtons map[string]subscriptionRefreshButton
	installResults             chan installResult
	testResults                chan nodeTestResult
	testProgress               chan [2]int
}

type nodeTestResult struct {
	values map[string]int64
	err    error
}

type installResult struct {
	err error
}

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

type ruleSourceResult struct {
	action string
	count  int
	err    error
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
	m.selectedRule, m.ruleMenuRow = -1, -1
	m.updateWindowLayout(c)
	// Scrollbars occupy layout space (classic mode) instead of overlaying the
	// content, so long lists never hide their trailing text under the bar.
	if surface, ok := c.Get[htmlui.Surface](c.Root()); ok {
		surface.ReserveScrollbarSpace = true
		if err := prepareEmojiLabels(&surface); err != nil {
			return err
		}
		emojiFont, err := c.Content().Font("emoji-font")
		if err != nil {
			return err
		}
		if face, err := font.LoadDefault(); err == nil {
			// Own the face so the bundled emoji fallback stays local to this window.
			m.systemFont = onixtext.NewFont(face)
			surface.Font = m.systemFont
		} else {
			surface.Font, err = c.Content().Font("ui-font")
			if err != nil {
				return err
			}
		}
		surface.Font.UseFallback(emojiFont.Face)
		if surface.Images != nil {
			m.ratePlot.assets = surface.Images.Provider
		}
		surface.Images = &htmlui.Images{Provider: &m.ratePlot}
		if err := c.Set(c.Root(), surface); err != nil {
			return err
		}
	}
	root, err := module.HTML(c, c.Root())
	if err != nil {
		return err
	}
	document := displayNode{root}
	m.document = document
	if err := m.initTitlebar(c.Host()); err != nil {
		return err
	}
	store, err := core.Open("")
	if err != nil {
		return err
	}
	m.store = store
	m.engine = core.NewEngine(store)
	if host := c.Host(); host != nil {
		m.wakeTun = host.RequestRender
	}
	m.settings = store.SettingsSnapshot()
	m.applySettingsDraft(m.settings)
	m.restoreUI()

	m.fetchResults = make(chan fetchResult, 8)
	m.subscriptionRefreshButtons = make(map[string]subscriptionRefreshButton)
	m.installResults = make(chan installResult, 1)
	m.testResults = make(chan nodeTestResult, 1)
	m.dnsResults = make(chan dnsResult, 1)
	m.ruleSourceResults = make(chan ruleSourceResult, 4)
	m.dnsType = "A"
	m.templates = make(map[string]displayNode, 5)
	m.lists = make(map[string]displayNode, 4)
	for _, entry := range []struct{ id, template string }{
		{"node-list", "row-template"},
		{"overview-grid", "overview-choice-template"},
		{"sub-list", "sub-template"},
		{"node-groups", "group-template"},
		{"traffic-list", "traffic-row-template"},
		{"rule-list", "rule-row-template"},
		{"rule-source-list", "rule-source-template"},
		{"proxy-bypass-list", "proxy-bypass-chip-template"},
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
	for _, id := range []string{"dialog-option-template", "rule-type-option-template", "chart-column-template", "list-empty-template"} {
		option, ok := document.FindByID(id)
		if !ok {
			return fmt.Errorf("gclash: missing template %q", id)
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
	m.initAppUpdate(c)
	m.renderCoreVersion()
	if node, ok := document.FindByID("config-path"); ok {
		node.SetText("配置：" + store.Path())
	}
	m.showView("overview")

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
	m.renderAll()
	m.refreshStatus()
	return nil
}

// Update refreshes live statistics about once per second and drains finished
// background subscription refreshes. Everything the counters need comes from
// the core's REST API, so a stat refresh is one background request.
func (m *Mod) Update(c *module.Context, _ module.Tick) error {
	m.updateWindowLayout(c)
	switch m.currentView {
	case "rules":
		m.refreshRuleRows(c.Content())
	case "overview", "nodes":
		m.refreshCards(c.Content())
	}
	m.pollAppUpdate()
	m.pollTunAction()
	drained := false
	rulesChanged := false
	m.pollRulePointer(c)
	m.pollNodePointer(c)
	for len(m.fetchResults) > 0 {
		result := <-m.fetchResults
		drained = true
		rulesChanged = true
		if result.err != nil {
			m.setStatus("订阅更新失败：" + result.err.Error())
			continue
		}
		m.setStatus(fmt.Sprintf("%s 更新完成，共 %d 个节点", result.name, result.nodes))
	}
	for len(m.installResults) > 0 {
		m.finishInstall(<-m.installResults)
		drained = true
	}
	if len(m.testProgress) > 0 {
		progress := <-m.testProgress
		m.setTestStatus(fmt.Sprintf("正在测试下载速度 · %d / %d", progress[0], progress[1]))
	}
	if len(m.testResults) > 0 {
		m.finishNodeTest(<-m.testResults)
	}
	for len(m.ruleSourceResults) > 0 {
		result := <-m.ruleSourceResults
		rulesChanged = true
		if result.err != nil {
			m.setRuleSourceStatus(result.action + "失败：" + result.err.Error())
		} else {
			m.setRuleSourceStatus(fmt.Sprintf("%s完成，共 %d 条规则", result.action, result.count))
		}
		if m.currentView == "rules" {
			m.renderRuleSources()
		}
	}
	// Replacing the option nodes on every tick discards native popup hover.
	if rulesChanged && m.currentView == "rules" {
		m.renderRuleViews()
	}
	for len(m.dnsResults) > 0 {
		result := <-m.dnsResults
		text := ""
		if result.err != nil {
			text = "查询失败：" + result.err.Error()
		} else if len(result.answers) == 0 {
			text = "没有查询到记录"
		}
		for _, answer := range result.answers {
			text += fmt.Sprintf("%s  %s  TTL %d  %s\n", answer.Name, dnsRecordType(answer.Type), answer.TTL, answer.Data)
		}
		if node, ok := m.document.FindByID("dns-result"); ok {
			node.SetTextareaText(text)
		}
	}
	if m.testing {
		m.tickTesting()
	}
	if m.installing {
		m.renderCoreInstall()
	}
	m.refreshLogs()
	m.refreshTraffic(c.Content())
	if drained {
		m.renderAll()
	} else {
		m.syncSubscriptionRefreshButtons()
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
	if time.Since(m.lastAutoUpdate) >= time.Minute {
		m.lastAutoUpdate = time.Now()
		go func() {
			updated, failed := m.engine.RefreshDueSubscriptions(time.Now())
			ruleUpdated, ruleFailed := m.engine.RefreshDueRuleSources(time.Now())
			if updated+failed+ruleUpdated+ruleFailed > 0 {
				m.fetchResults <- fetchResult{name: "自动更新", nodes: updated + ruleUpdated, err: nil}
			}
		}()
	}
	return nil
}

func (m *Mod) initTitlebar(host *module.Host) error {
	bar, ok := m.document.FindByID("titlebar")
	if !ok {
		return errors.New("gclash: missing titlebar")
	}
	if runtime.GOOS == "darwin" {
		// Onix keeps the native traffic lights over the full-size content view.
		bar.SetAttribute("data-native-buttons", "true")
	}
	drag, ok := bar.FindByID("titlebar-drag")
	if !ok {
		return errors.New("gclash: missing titlebar drag region")
	}
	if host != nil && host.SetWindowDragRegion != nil {
		host.SetWindowDragRegion(func(x, y float64) bool {
			box, visible := drag.Bounds()
			return visible && x >= float64(box.X) && x < float64(box.X+box.Width) &&
				y >= float64(box.Y) && y < float64(box.Y+box.Height)
		})
	}
	return nil
}

// Destroy stops the core and removes system side effects.
func (m *Mod) Destroy(c *module.Context) error {
	if host := c.Host(); host != nil && host.SetWindowDragRegion != nil {
		host.SetWindowDragRegion(nil)
	}
	if m.appUpdate.cancel != nil {
		m.appUpdate.cancel()
	}
	if m.testCancel != nil {
		m.testCancel()
	}
	var err error
	if m.engine != nil {
		err = m.engine.Shutdown()
	}
	if m.testDone != nil {
		<-m.testDone
	}
	return errors.Join(err, m.ratePlot.texture.Dispose(), m.systemFont.Dispose())
}

// OnMessage handles DOM clicks and form value changes.
func (m *Mod) OnMessage(c *module.Context, message module.Message) error {
	if message.Topic != module.InputTopic {
		return nil
	}
	event, ok := message.Value[module.Input]()
	if !ok {
		return module.ErrType
	}
	switch event.HTMLKind {
	case htmlui.EventClick:
		// Window controls stay available while a dialog owns the content pane.
		if host := c.Host(); host != nil {
			var action func()
			switch event.HTMLID {
			case "window-minimize":
				action = host.Minimize
			case "window-maximize":
				action = host.ToggleMaximize
			case "window-close":
				action = host.RequestClose
			}
			if action != nil {
				action()
				return nil
			}
		}
		return m.onClick(event.HTMLID)
	case htmlui.EventSubmit:
		if m.networkDraft.dialog == "sysproxy" && event.HTMLID == "proxy-bypass" {
			m.networkDraft.fields["proxy-bypass"] = event.Value
			m.onNetworkSettingsClick("add-proxy-bypass")
		}
	case htmlui.EventInput:
		// Native selects emit both events on commit.
		if event.HTMLID == "overview-group" || event.HTMLID == "tun-stack" {
			return nil
		}
		fallthrough
	case htmlui.EventChange:
		m.onChange(event.HTMLID, event.Value)
	}
	return nil
}

func (m *Mod) onClick(id string) error {
	if m.networkDraft.dialog != "" {
		m.onNetworkSettingsClick(id)
		return nil
	}
	if m.nodeImportOpen {
		switch id {
		case "node-import-close":
			m.setNodeImportOpen(false)
		case "node-clear":
			m.clearNodeDraft()
			m.setNodeImportStatus(nodeImportHint)
		case "node-add":
			m.importNodes()
			m.renderAll()
		}
		return nil
	}
	if key, ok := strings.CutPrefix(id, "overview-pick-"); ok {
		if name, err := url.PathUnescape(key); err == nil {
			m.pickOverviewNode(name)
		}
		return nil
	}
	if strings.HasPrefix(id, "node-ping-") || strings.HasPrefix(id, "node-download-") {
		action, key, _ := strings.Cut(strings.TrimPrefix(id, "node-"), "-")
		if group, nodeID, found := strings.Cut(key, "|"); found {
			m.testNodeByID(group, nodeID, action == "download")
		}
		return nil
	}
	if strings.HasPrefix(id, "sub-toggle-") {
		m.toggleSubscription(indexSuffix(id, "sub-toggle-"))
		return nil
	}
	if strings.HasPrefix(id, "rule-source-toggle-") {
		// Keep the row mounted so its switch can finish the transition.
		m.toggleRuleSource(id)
		return nil
	}
	handled := true
	switch id {
	case "app-update-check", "app-update-action", "app-update-later":
		m.appUpdateAction(id)
		return nil
	case "theme-light", "theme-dark":
		m.setTheme(strings.TrimPrefix(id, "theme-"))
		return nil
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
		m.refreshStatus()
		return nil
	case "tun-component":
		m.manageTunComponent()
		return nil
	case "toggle-tun":
		m.toggleTun()
		m.renderSwitches()
		m.refreshStatus()
		return nil
	case "open-sysproxy-settings":
		m.openNetworkSettings("sysproxy")
		return nil
	case "open-tun-settings":
		if m.tunResult == nil {
			m.openNetworkSettings("tun")
		}
		return nil
	case "overview-sort", "overview-ping", "overview-download":
		group := m.overviewSelector
		if m.currentView != "overview" || group.Name == "" {
			return nil
		}
		if id == "overview-sort" {
			m.cycleGroupSort(groupSlug(group.Name))
		} else {
			members := overviewMembers(group.All, m.store.Snapshot().Nodes)
			m.testGroup(nodeGroup{Label: group.Name, Nodes: members}, id == "overview-download")
		}
		m.renderOverviewProxy()
		return nil
	case "node-test":
		if m.testCancel != nil {
			m.testCancel()
		} else {
			m.testAllNodes()
		}
		return nil
	case "node-import-open":
		m.setNodeImportOpen(true)
		return nil
	case "sub-add":
		m.addSubscription()
	case "sub-refresh-all":
		m.refreshAll()
	case "rule-add":
		m.openRuleDialog()
	case "rule-source-add":
		m.addRuleSource()
	case "rule-search-clear":
		m.ruleQuery = ""
		m.ruleTypeFilter = ""
		if node, ok := m.document.FindByID("rule-search"); ok {
			node.SetAttribute("value", "")
		}
		m.renderRuleViews()
	case "rule-dialog-close", "rule-dialog-cancel":
		m.closeRuleDialog()
	case "rule-dialog-save":
		m.saveRuleDialog()
	case "set-save":
		m.saveSettings()
	case "core-refresh":
		m.redetectCore()
	case "log-pause":
		m.logPaused = !m.logPaused
		m.renderLogs()
	case "traffic-pause":
		m.trafficPaused = !m.trafficPaused
		m.renderTraffic()
	case "traffic-dialog-close":
		if dialog, ok := m.document.FindByID("traffic-dialog"); ok {
			dialog.SetHidden(true)
		}
	case "node-hide-unavailable":
		m.hideUnavailable = !m.hideUnavailable
		m.renderNodeList()
		m.persistUI()
	case "dns-query":
		m.setStatus("正在查询 DNS…")
		go func() {
			answers, err := m.engine.QueryDNS(m.dnsName, m.dnsType)
			m.dnsResults <- dnsResult{answers: answers, err: err}
		}()
	case "log-src-all":
		m.logSource = "all"
		m.renderLogs()
		m.persistUI()
	case "log-src-core":
		m.logSource = "core"
		m.renderLogs()
		m.persistUI()
	case "log-src-gui":
		m.logSource = "gui"
		m.renderLogs()
		m.persistUI()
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
	case "traffic-close-all":
		if err := m.engine.CloseAllConnections(); err != nil {
			m.setStatus(err.Error())
		}
		m.renderTraffic()
	case "core-restart":
		if err := m.engine.RestartCore(); err != nil {
			m.setStatus("重启内核失败：" + err.Error())
		} else {
			m.setStatus("内核已重启")
		}
	case "core-update-geo":
		m.setStatus("正在更新 Geo 数据…")
		go func() {
			if err := m.engine.UpdateGeoData(); err != nil {
				m.engine.Log("error", "Geo 数据更新失败：%v", err)
			}
		}()
	case "core-reload":
		if err := m.engine.Apply(); err != nil {
			m.setStatus("重载配置失败：" + err.Error())
		} else {
			m.setStatus("配置已重载")
		}
	case "config-export":
		if err := m.store.WriteBackup(); err != nil {
			m.setStatus("导出失败：" + err.Error())
		} else {
			m.setStatus("备份已写入 " + m.store.BackupPath())
		}
	case "config-import-btn":
		m.importConfig()
	case "core-flush-dns":
		if err := m.engine.FlushDNSCache(); err != nil {
			m.setStatus(err.Error())
		} else {
			m.setStatus("DNS 与 Fake-IP 缓存已清理")
		}
	case "set-autostart":
		m.updateAutostart(true)
		return nil
	case "set-record-traffic":
		if err := m.engine.SetTrafficEnabled(!m.engine.TrafficEnabled()); err != nil {
			m.setStatus(err.Error())
		}
		m.renderTrafficSwitch()
		return nil
	case "log-refresh":
		m.renderLogs()
	case "log-clear":
		m.engine.Logs().Clear()
		m.renderLogs()
	case "core-install", "core-install-banner":
		m.installCore()
	case "set-lan":
		m.setAllowLan = !m.setAllowLan
		m.renderSwitch("set-lan", m.setAllowLan)
		return nil
	case "set-ipv6":
		m.setIPv6 = !m.setIPv6
		m.renderSwitch("set-ipv6", m.setIPv6)
		return nil
	case "set-unified":
		m.setUnified = !m.setUnified
		m.renderSwitch("set-unified", m.setUnified)
		return nil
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
	case id == "node-menu-delete":
		m.deleteNodeFromMenu()
	case id == "node-menu-test":
		nodeID := m.nodeMenuID
		m.closeNodeMenu()
		m.testNodeByID("", nodeID, m.downloadMode)
	case strings.HasPrefix(id, "group-toggle-"):
		m.toggleGroup(strings.TrimPrefix(id, "group-toggle-"))
	case strings.HasPrefix(id, "group-sort-"):
		m.cycleGroupSort(strings.TrimPrefix(id, "group-sort-"))
	case strings.HasPrefix(id, "group-ping-"), strings.HasPrefix(id, "group-download-"):
		action, slug, _ := strings.Cut(strings.TrimPrefix(id, "group-"), "-")
		for _, group := range m.groupNodes(m.store.NodeSnapshot()) {
			if groupSlug(group.Label) == slug {
				m.testGroup(group, action == "download")
				break
			}
		}
	case id == "node-toggle-all":
		m.toggleAllGroups()
	case strings.HasPrefix(id, "sub-refresh-"):
		m.refreshSubscription(indexSuffix(id, "sub-refresh-"))
	case strings.HasPrefix(id, "sub-del-"):
		m.deleteSubscription(indexSuffix(id, "sub-del-"))
	case strings.HasPrefix(id, "traffic-info-"):
		m.showConnectionDetails(strings.TrimPrefix(id, "traffic-info-"))
	case strings.HasPrefix(id, "traffic-close-"):
		if err := m.engine.CloseConnection(strings.TrimPrefix(id, "traffic-close-")); err != nil {
			m.setStatus(err.Error())
		}
		m.renderTraffic()
	case strings.HasPrefix(id, "rule-source-delete-"):
		m.deleteRuleSource(indexSuffix(id, "rule-source-delete-"))
	case strings.HasPrefix(id, "rule-source-refresh-"):
		m.refreshRuleSource(indexSuffix(id, "rule-source-refresh-"))
	case strings.HasPrefix(id, "extrarule-del-"):
		m.deleteExtraRule(indexSuffix(id, "extrarule-del-"))
	case id == "rule-menu-delete":
		m.deleteRuleFromMenu()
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
	if m.networkDraft.dialog != "" {
		if _, ok := m.networkDraft.fields[id]; ok {
			m.networkDraft.fields[id] = value
		}
		return
	}
	if m.nodeImportOpen {
		if id == "node-input" {
			m.draftNodes = value
		}
		return
	}
	switch id {
	case "node-search":
		m.nodeQuery = value
		m.renderNodeList()
	case "dns-name":
		m.dnsName = value
	case "dns-type":
		m.dnsType = value
	case "tun-stack":
		m.setTunStack(value)
	case "overview-group":
		if m.settings.Mode == core.ModeRule {
			m.overviewGroup = value
			m.setOverviewProxyError("")
			m.renderOverviewProxy()
			m.persistUI()
		}
	case "config-import":
		m.importDraft = value
	case "traffic-search":
		m.trafficQuery = value
		m.renderTraffic()
	case "log-search":
		m.logQuery = value
		m.renderLogs()
	case "log-level-filter":
		m.logLevelFilter = value
		m.renderLogs()
		m.persistUI()
	case "traffic-status-filter":
		m.trafficStatusFilter = value
		m.renderTraffic()
	case "sub-url":
		m.draftSubURL = value
	case "rule-type":
		m.draftRuleType = value
	case "rule-policy":
		m.draftRulePolicy = value
	case "rule-content":
		m.ruleContentDraft = value
	case "rule-source-url":
		m.ruleSourceURL = value
	case "rule-search":
		m.ruleQuery = value
		m.renderRuleViews()
	case "rule-type-filter":
		m.ruleTypeFilter = value
		m.renderRuleViews()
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
			if chart, ok := m.document.FindByID("rate-chart"); ok {
				chart.Clear()
			}
			m.rateColumns = nil
		case "traffic":
			m.lists["traffic-list"].Clear()
			if pane, ok := m.document.FindByID("traffic-scroll"); ok {
				pane.RemoveAttribute("data-rows-fit")
			}
			m.trafficTable = trafficTable{}
		}
	}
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
	m.renderNavigation()
	switch view {
	case "overview":
		m.renderRateChart(m.engine.Snapshot())
	case "logs":
		m.renderLogs()
	case "rules":
		m.renderRuleProviderStatus()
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

func (m *Mod) setMode(mode core.Mode) {
	if err := m.engine.SetMode(mode); err != nil {
		m.setStatus("切换模式失败：" + err.Error())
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
	if err := m.store.ImportJSON([]byte(payload)); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.settings = m.store.SettingsSnapshot()
	m.applySettingsDraft(m.settings)
	m.restoreUI()
	if err := m.engine.Apply(); err != nil {
		m.setStatus("备份已导入，但内核未能应用：" + err.Error())
	} else {
		m.setStatus("备份已导入并应用")
	}
	m.importDraft = ""
	m.resetInput("config-import-slot", "config-import", "粘贴备份 JSON 后点击导入恢复")
	m.renderAll()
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

func (m *Mod) setTunStack(stack string) {
	if m.tunResult != nil || m.settings.TunStackOrDefault() == stack {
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

func (m *Mod) testAllNodes() {
	state := m.store.NodeSnapshot()
	var nodes []core.Node
	for _, group := range m.groupNodes(state) {
		nodes = append(nodes, group.Nodes...)
	}
	m.startNodeTest(nodes, "全部节点", "", m.downloadMode)
}

func (m *Mod) finishNodeTest(result nodeTestResult) {
	download := m.testingDownload
	m.testing = false
	m.testingDownload = false
	m.testProgress = nil
	m.testCancel = nil
	m.testDone = nil
	m.renderTesting()
	defer m.renderNodeList()
	defer m.renderOverviewProxy()
	defer func() { m.testNodes = nil }()
	label := "延迟测试"
	if download {
		label = "下载测速"
	}
	successful := 0
	if len(result.values) > 0 {
		if err := m.store.Update(func(state *core.State) error {
			for index := range state.Nodes {
				node := &state.Nodes[index]
				value, measured := result.values[node.Name]
				if !measured || m.testNodes[node.Name] != node.ID {
					continue
				}
				if download {
					node.DownloadRate = value
				} else {
					node.Delay = int(value)
				}
			}
			return nil
		}); err != nil {
			m.setTestStatus(err.Error())
			return
		}
		for _, value := range result.values {
			if value > 0 {
				successful++
			}
		}
	}
	switch {
	case errors.Is(result.err, context.Canceled):
		m.setTestStatus(fmt.Sprintf("已停止%s，已测试 %d 个节点", label, len(result.values)))
	case result.err != nil:
		m.setTestStatus(label + "失败：" + result.err.Error())
	case len(result.values) == 0:
		m.setTestStatus("没有可测速的节点")
	default:
		m.setTestStatus(fmt.Sprintf("%s完成：%d 个可用 / 共 %d 个", label, successful, len(result.values)))
	}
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

// tickTesting updates the visible spinners without rebuilding the list.
func (m *Mod) tickTesting() {
	if time.Since(m.lastTestTick) < 220*time.Millisecond {
		return
	}
	m.lastTestTick = time.Now()
	m.testSeen++
	m.paintTestingCells()
}

func (m *Mod) paintTestingCells() {
	frame := spinnerFrame(m.testSeen)
	for _, node := range m.overviewCards.testCells {
		node.SetText(frame)
	}
	for _, group := range m.nodeGroups {
		for _, node := range group.testCells {
			node.SetText(frame)
		}
	}
}

func (m *Mod) renderTesting() {
	button, ok := m.document.FindByID("node-test")
	if !ok {
		return
	}
	label := "测试全部延迟"
	icon := "icons/group-ping.svg"
	class := "ghost node-action"
	if m.downloadMode && !m.testing {
		label = "测试全部下载速度"
		icon = "icons/group-download.svg"
	}
	if m.testing {
		class += " testing"
		label = "测试中"
		if m.testingDownload {
			label = "停止测速"
			icon = "icons/group-stop.svg"
		}
	}
	button.SetAttribute("class", class)
	button.SetAttribute("aria-label", label)
	if image, ok := button.FindByID("node-test-icon"); ok {
		image.SetAttribute("src", icon)
	}
	if hint, ok := m.document.FindByID("node-test-hint"); ok {
		hint.SetText(label)
	}
}

func (m *Mod) pickNodeByID(group, id string) {
	state := m.store.Snapshot()
	name := ""
	if strings.HasPrefix(id, "builtin:") {
		// Built-ins such as DIRECT are not store nodes; the id carries the
		// proxy name itself.
		if candidate := strings.TrimPrefix(id, "builtin:"); core.BuiltinProxy(candidate) {
			name = candidate
		}
	}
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
	m.settings = m.store.SettingsSnapshot()
	if m.settings.Mode == core.ModeRule && m.engine.Snapshot().Tun {
		m.overviewGroup = m.settings.TunGroup
		m.persistUI()
	}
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

// nodeRowHandle retains a card's bounds and stable id for context-menu actions.
type nodeRowHandle struct {
	root displayNode
	id   string
}

type renderedNodeGroup struct {
	pane displayNode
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

func (m *Mod) testNodeByID(group, id string, download bool) {
	if m.testing || id == "" {
		return
	}
	var nodes []core.Node
	groupID := ""
	switch m.currentView {
	case "overview":
		if group != url.PathEscape(m.overviewCards.selector) {
			return
		}
		nodes = m.overviewCards.nodes
		groupID = groupSlug(m.overviewCards.selector)
	case "nodes":
		if download != m.downloadMode {
			return
		}
		nodes = m.store.NodeSnapshot().Nodes
	}
	for _, node := range nodes {
		if node.ID == id {
			m.startNodeTest([]core.Node{node}, node.Name, groupID, download)
			m.renderOverviewProxy()
			return
		}
	}
}

func (m *Mod) testGroup(group nodeGroup, download bool) {
	slug := groupSlug(group.Label)
	if m.testing {
		if download && m.testGroupID == slug && m.testCancel != nil {
			m.testCancel()
		}
		return
	}
	if m.downloadMode != download {
		m.downloadMode = download
		m.persistUI()
		m.renderTesting()
	}
	m.startNodeTest(group.Nodes, group.Label, slug, download)
}

func (m *Mod) setTestStatus(text string) {
	m.testStatus = text
	m.setStatus(text)
	m.renderOverviewTestStatus()
}

func (m *Mod) renderOverviewTestStatus() {
	if m.currentView != "overview" {
		return
	}
	if status, ok := m.document.FindByID("overview-test-status"); ok {
		status.SetText(m.testStatus)
		status.SetHidden(m.testStatus == "" || m.testGroupID != groupSlug(m.overviewSelector.Name))
	}
}

func (m *Mod) startNodeTest(nodes []core.Node, label, groupID string, download bool) {
	if m.testing {
		return
	}
	m.testGroupID = groupID
	if !m.engine.Enabled || !m.engine.ProcessAlive() {
		m.setTestStatus("内核未运行，无法测速")
		return
	}
	targets := make(map[string]string, len(nodes))
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if _, found := targets[node.Name]; found || node.ID == "" || strings.HasPrefix(node.ID, "builtin:") {
			continue
		}
		targets[node.Name] = node.ID
		names = append(names, node.Name)
	}
	if len(names) == 0 {
		m.setTestStatus("没有可测速的节点")
		return
	}
	m.testing = true
	m.testingDownload = download
	m.testNodes = targets
	m.testSeen = -1
	if download {
		m.setTestStatus("正在测试下载速度 · " + label)
	} else {
		m.setTestStatus("正在测试 Ping · " + label)
	}
	m.renderTesting()
	m.renderNodeList()
	if download {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		progress := make(chan [2]int, 1)
		m.testProgress = progress
		m.testCancel, m.testDone = cancel, done
		go func() {
			defer close(done)
			defer cancel()
			values, err := m.engine.TestDownloads(ctx, names, func(completed, total int) {
				select {
				case progress <- [2]int{completed, total}:
				default:
				}
			})
			m.testResults <- nodeTestResult{values: values, err: err}
		}()
		return
	}
	go func() {
		delays := m.engine.TestNodeDelays(names)
		if delays == nil {
			m.testResults <- nodeTestResult{err: errors.New("内核没有返回结果")}
			return
		}
		values := make(map[string]int64, len(delays))
		for name, delay := range delays {
			values[name] = int64(delay)
		}
		m.testResults <- nodeTestResult{values: values}
	}()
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
		node.SetText(text)
	}
}

// clearNodeDraft empties the import textarea.
func (m *Mod) clearNodeDraft() {
	m.draftNodes = ""
	m.resetInput("node-input-slot", "node-input", "粘贴分享链接，每行一条")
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

func (m *Mod) toggleSubscription(index int) {
	state := m.store.NodeSnapshot()
	if index < 0 || index >= len(state.Subscriptions) {
		return
	}
	sub := state.Subscriptions[index]
	sub.Enabled = !sub.Enabled
	if err := m.store.SetSubscriptionEnabled(sub.ID, sub.Enabled); err != nil {
		m.setStatus(err.Error())
		return
	}
	applyErr := m.engine.Apply()
	// Update the mounted cards so the clicked thumb retains its position
	// and a change of active node also updates the other card's highlight.
	state = m.store.NodeSnapshot()
	activeID := m.activeSubscriptionID(state)
	for i, current := range state.Subscriptions {
		if card, ok := m.lists["sub-list"].FindByID("sub-card-" + strconv.Itoa(i)); ok {
			card.SetAttribute("class", subscriptionCardClass(current, activeID))
		}
	}
	if toggle, ok := m.document.FindByID("sub-toggle-" + strconv.Itoa(index)); ok {
		setSubscriptionSwitch(toggle, sub.Enabled)
	}
	if applyErr != nil {
		m.setStatus("订阅状态已保存，但应用失败：" + applyErr.Error())
		return
	}
	m.setStatus("订阅 " + subDisplayName(sub) + " 已" + onOff(sub.Enabled))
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

// renderAll refreshes shared controls and the dynamic content of the active page.
func (m *Mod) renderAll() {
	m.renderModePills()
	m.renderSwitches()
	m.renderOverviewProxy()
	m.renderNodeList()
	switch m.currentView {
	case "subscriptions":
		m.renderSubscriptionList()
	case "rules":
		m.renderRuleSources()
	}
	m.renderCounters()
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
		option.SetText(group.Name)
		selectNode.Append(option)
	}
	selectNode.SetSelectedIndex(selected)
	setDisabled(selectNode, len(groups) == 1)
	m.renderOverviewNodes(groups[selected], state.Nodes)
}

func overviewMembers(names []string, nodes []core.Node) []core.Node {
	byName := make(map[string]core.Node, len(nodes))
	for _, node := range nodes {
		byName[node.Name] = node
	}
	members := make([]core.Node, 0, len(names))
	for _, name := range names {
		node, ok := byName[name]
		if !ok {
			// Built-ins and nested groups remain selectable but have no measurements.
			node = core.Node{Name: name}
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
	canTest := slices.ContainsFunc(members, func(node core.Node) bool { return node.ID != "" })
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
	m.overviewCards.active = group.All[max(0, slices.Index(group.All, group.Now))]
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
		label.SetText(name)
		releaseIDs(card, label)
		if node.ID != "" {
			m.renderNodeMetric(cards, delay, node, false)
			m.renderNodeMetric(cards, download, node, true)
		} else {
			delay.Remove()
			download.Remove()
		}
		button.SetAttribute("id", "overview-pick-"+url.PathEscape(name))
		button.SetAttribute("title", name)
		button.SetAttribute("aria-label", name)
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
			m.setStatus(group.Name + " 已切换到 " + name)
		}
	}
	m.renderOverviewProxy()
}

func (m *Mod) setOverviewProxyError(message string) {
	if node, ok := m.document.FindByID("overview-proxy-error"); ok {
		node.SetText(message)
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
	}
}

func (m *Mod) renderSwitches() {
	m.settings = m.store.SettingsSnapshot()
	m.setNetworkSelect("tun-stack", tunStacks, m.settings.TunStackOrDefault())
	m.renderSwitch("set-lan", m.setAllowLan)
	m.renderSwitch("set-ipv6", m.setIPv6)
	m.renderSwitch("set-unified", m.setUnified)
}

func (m *Mod) renderSwitch(id string, on bool) {
	node, ok := m.document.FindByID(id)
	if ok {
		setSwitch(node, on)
	}
}

func setSwitch(node displayNode, on bool) {
	class := "switch"
	if on {
		class = "switch on"
	}
	node.SetAttribute("class", class)
	node.SetAttribute("aria-checked", strconv.FormatBool(on))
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
	m.updateAutostart(false)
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
			status.SetText("无法设置开机启动：" + err.Error())
		}
	}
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
func (m *Mod) updateLogCounters(shown, coreLines, guiLines int) {
	node, ok := m.document.FindByID("log-count")
	if !ok {
		return
	}
	node.SetText(fmt.Sprintf("%d 条日志 · 内核 %d · GUI %d", shown, coreLines, guiLines))
}

// refreshLogs redraws the pane when the log view is open and something new
// arrived, so the window does not rebuild the text node on every tick.
func (m *Mod) refreshLogs() {
	if m.currentView != "logs" || m.logPaused {
		return
	}
	_, _, revision := m.engine.Logs().Stats()
	if revision == m.logSeen {
		return
	}
	m.renderLogs()
}

// renderLogs redraws the log pane. The whole pane is one text node, which keeps
// a thousand lines cheap to update every second.
func (m *Mod) renderLogs() {
	if pause, found := m.document.FindByID("log-pause"); found {
		if m.logPaused {
			pause.SetText("继续刷新")
		} else {
			pause.SetText("暂停刷新")
		}
	}
	list, ok := m.document.FindByID("log-list")
	if !ok {
		return
	}
	logs := m.engine.Logs()
	coreLines, guiLines, revision := logs.Stats()
	m.logSeen = revision
	entries := logs.Lines(m.logSource)
	query := strings.ToLower(strings.TrimSpace(m.logQuery))
	filtered := entries[:0]
	for _, entry := range entries {
		if m.logLevelFilter != "" && !strings.EqualFold(entry.Level, m.logLevelFilter) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(entry.Line()), query) {
			continue
		}
		filtered = append(filtered, entry)
	}
	entries = filtered
	// The counters are refreshed even when the pane is empty, otherwise a clear
	// would leave the old totals on screen.
	m.updateLogCounters(len(entries), coreLines, guiLines)
	if len(entries) == 0 {
		list.SetTextareaText("")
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
	size := 0
	for _, entry := range entries[start:] {
		size += len(entry.Message) + 20 // timestamp, level, separators and newline
	}
	builder.Grow(size)
	for index, entry := range entries[start:] {
		if index > 0 {
			builder.WriteByte('\n')
		}
		builder.WriteString(entry.Line())
	}
	list.SetTextareaText(builder.String())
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

func (m *Mod) showConnectionDetails(id string) {
	for _, conn := range m.trafficTable.records {
		if conn.ID != id {
			continue
		}
		status := "活动"
		if conn.Closed {
			status = "已结束"
		}
		text := fmt.Sprintf("ID：%s\n状态：%s\n协议：%s\n来源：%s\n目标：%s\n目标 IP：%s\n代理链路：%s\n规则：%s %s\n开始：%s\n上传总量：%s\n下载总量：%s\n上传速率：%s/s\n下载速率：%s/s",
			conn.ID, status, conn.Network, conn.Source, conn.Address, cmp.Or(conn.Destination, "—"),
			strings.Join(conn.Chains, " → "), conn.Rule, conn.RulePayload, conn.Start.Format("2006-01-02 15:04:05"),
			formatBytes(conn.Upload), formatBytes(conn.Download), formatRate(conn.UploadRate), formatRate(conn.DownloadRate))
		if details, ok := m.document.FindByID("traffic-details"); ok {
			details.SetTextareaText(text)
		}
		if dialog, ok := m.document.FindByID("traffic-dialog"); ok {
			dialog.SetHidden(false)
		}
		return
	}
}

// renderTraffic redraws live and closed connections in one newest-first table.
// Active rows stay on top; closing a connection moves its row into history.
func (m *Mod) renderTraffic() {
	m.trafficTick = time.Now()
	if pause, found := m.document.FindByID("traffic-pause"); found {
		if m.trafficPaused {
			pause.SetText("继续刷新")
		} else {
			pause.SetText("暂停刷新")
		}
	}
	stats := m.engine.Traffic()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	set("traffic-up-rate", formatRate(stats.UploadRate)+"/s")
	set("traffic-down-rate", formatRate(stats.DownloadRate)+"/s")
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
	connections := stats.Active
	switch m.trafficStatusFilter {
	case "closed":
		connections = stats.History
	case "active":
	default:
		connections = append(connections, stats.History...)
	}
	query := strings.ToLower(strings.TrimSpace(m.trafficQuery))
	if query != "" {
		filtered := connections[:0]
		for _, conn := range connections {
			haystack := strings.ToLower(conn.Address + " " + conn.Destination + " " + strings.Join(conn.Chains, " ") + " " + conn.Rule)
			if strings.Contains(haystack, query) {
				filtered = append(filtered, conn)
			}
		}
		clear(connections[len(filtered):])
		connections = filtered
	}
	set("traffic-filter-count", fmt.Sprintf("显示 %d 条", len(connections)))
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
	m.trafficTable.records = connections
	m.renderTrafficRows(true)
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
	nodes, subscriptions := m.store.Counts()
	if node, ok := m.document.FindByID("node-count"); ok {
		node.SetText(fmt.Sprintf("%d 个节点", nodes))
	}
	if node, ok := m.document.FindByID("sub-count"); ok {
		node.SetText(fmt.Sprintf("%d 个订阅", subscriptions))
	}
}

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
// trailing 「未分组」 bucket. In global mode, the GLOBAL selector also
// appears so its outbound can be changed on this page.
func (m *Mod) groupNodes(state core.State) []nodeGroup {
	enabledSubs := make(map[string]bool, len(state.Subscriptions))
	for _, sub := range state.Subscriptions {
		enabledSubs[sub.ID] = sub.Enabled
	}
	byName := make(map[string]core.Node, len(state.Nodes))
	for _, node := range state.Nodes {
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
			nodes := make([]core.Node, 0, len(group.Proxies))
			for _, member := range group.Proxies {
				node, ok := byName[member]
				if !ok {
					// A reference to another group stays hidden, but mihomo
					// built-ins such as DIRECT are selectable members, so they
					// get a synthetic card of their own.
					if core.BuiltinProxy(member) {
						nodes = append(nodes, core.Node{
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
	rest := make([]core.Node, 0, len(state.Nodes))
	for _, node := range state.Nodes {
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
		var nodes []core.Node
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
		if query != "" {
			matches := group.Nodes[:0]
			for _, node := range group.Nodes {
				if strings.Contains(strings.ToLower(node.Name+" "+node.Type), query) || strings.Contains(strings.ToLower(group.Label), query) {
					matches = append(matches, node)
				}
			}
			group.Nodes = matches
			if len(group.Nodes) == 0 {
				continue
			}
		}
		scrollID := "group-scroll-" + groupSlug(group.Label) + "-" + strconv.Itoa(index)
		container.Append(m.groupSection(group, active, order, scrollID, previousGroups[scrollID]))
	}
}

func (m *Mod) sortGroupNodes(nodes []core.Node, order int) {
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

func setGroupSortButton(button, icon displayNode, order int) {
	option := nodeSortOptions[order]
	label := option.label + "，点击切换排序"
	button.SetAttribute("aria-label", label)
	button.SetAttribute("title", label)
	icon.SetAttribute("src", option.icon)
}

func setDisabled(button displayNode, disabled bool) {
	if disabled {
		button.SetAttribute("disabled", "")
	} else {
		button.RemoveAttribute("disabled")
	}
}

func (m *Mod) renderGroupTestButtons(ping, download, icon displayNode, groupID string, canTest bool) {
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
func (m *Mod) groupSection(group nodeGroup, active map[string]string, order int, scrollID string, rendered *renderedNodeGroup) displayNode {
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
	m.renderGroupTestButtons(ping, download, downloadIcon, groupID, true)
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
	head.SetAttribute("aria-label", group.Label)
	head.SetAttribute("title", "展开或折叠 "+group.Label)
	caretIcon := "icons/caret-down.svg"
	if collapsed {
		caretIcon = "icons/caret-right.svg"
	}
	caret.SetAttribute("src", caretIcon)
	name.SetText(group.Label)
	count.SetText(strconv.Itoa(len(group.Nodes)) + " 个")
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

func (m *Mod) renderSubscriptionList() {
	list, ok := m.lists["sub-list"]
	if !ok {
		return
	}
	state := m.store.NodeSnapshot()
	list.Clear()
	clear(m.subscriptionRefreshButtons)
	if len(state.Subscriptions) == 0 {
		list.Append(m.messageRow("还没有订阅，粘贴订阅地址即可添加"))
		return
	}
	activeID := m.activeSubscriptionID(state)
	for index, sub := range state.Subscriptions {
		list.Append(m.subscriptionRow(index, sub, activeID))
	}
	m.syncSubscriptionRefreshButtons()
}

func (m *Mod) syncSubscriptionRefreshButtons() {
	for id, refresh := range m.subscriptionRefreshButtons {
		started := m.engine.SubscriptionRefreshStarted(id)
		if refresh.started == started {
			continue
		}
		if started.IsZero() {
			refresh.button.RemoveAttribute("aria-busy")
			refresh.icon.RemoveAttribute("class")
			refresh.icon.RemoveAttribute("style")
		} else {
			refresh.button.SetAttribute("aria-busy", "true")
			refresh.icon.SetAttribute("class", "sub-refreshing")
			// Resume at the current angle if a redraw replaced the icon.
			refresh.icon.SetAttribute("style", fmt.Sprintf("animation-delay: -%dms", time.Since(started).Milliseconds()))
		}
		refresh.started = started
		m.subscriptionRefreshButtons[id] = refresh
	}
}

// releaseIDs clears the template ids a clone inherited. Rows repeat in the
// document, so leaving the ids in place would make FindByID ambiguous.
func releaseIDs(nodes ...displayNode) {
	for _, node := range nodes {
		node.RemoveAttribute("id")
	}
}

// messageRow spans the result grid without exposing inactive row controls.
func (m *Mod) messageRow(text string) displayNode {
	item := m.templates["list-empty-template"].Clone()
	item.RemoveAttribute("id")
	item.SetText(text)
	return item
}

func (m *Mod) nodeRow(node core.Node, group *renderedNodeGroup) row {
	item := row{root: m.templates["row-template"].Clone()}
	item.pick, _ = item.root.FindByID("row-pick")
	item.name, _ = item.root.FindByID("row-name")
	item.kind, _ = item.root.FindByID("row-type")
	item.delay, _ = item.root.FindByID("row-delay")
	item.dot, _ = item.root.FindByID("row-dot")
	item.name.SetText(node.Name)
	protocol := strings.ToUpper(strings.TrimSpace(node.Type))
	item.kind.SetText(protocol)
	item.kind.SetAttribute("data-protocol", protocol)
	releaseIDs(item.name, item.kind, item.dot)
	m.renderNodeMetric(&group.cardGrid, item.delay, node, m.downloadMode)
	class := "node-card clickable"
	if node.Name == group.active {
		class = "node-card clickable active"
		item.dot.SetAttribute("class", "dot on")
	}
	item.root.RemoveAttribute("id")
	item.root.SetAttribute("class", class)
	item.pick.SetAttribute("id", "pick-"+group.selector+"|"+node.ID)
	item.pick.SetAttribute("title", "点击将 "+group.selector+" 切换到 "+node.Name)
	item.pick.SetAttribute("aria-label", node.Name)
	return item
}

func (m *Mod) subscriptionRow(index int, sub core.Subscription, activeID string) displayNode {
	card := m.templates["sub-template"].Clone()
	name, _ := card.FindByID("row-name")
	count, _ := card.FindByID("row-count")
	state, _ := card.FindByID("row-state")
	toggle, _ := card.FindByID("row-toggle")
	refresh, _ := card.FindByID("row-refresh")
	refreshIcon, _ := card.FindByID("row-refresh-icon")
	remove, _ := card.FindByID("row-delete")

	displayName := subDisplayName(sub)
	name.SetText(displayName)
	name.SetAttribute("title", displayName)
	summary := fmt.Sprintf("%d 个节点", sub.NodeCount)
	if len(sub.Groups) > 0 {
		summary += fmt.Sprintf(" · %d 个策略组", len(sub.Groups))
	}
	count.SetText(summary)

	switch {
	case sub.LastError != "":
		state.SetText("更新失败")
		state.SetAttribute("class", "sub-alert")
		state.SetAttribute("title", sub.LastError)
	case sub.UpdatedAt.IsZero():
		state.SetText("待更新")
	default:
		state.SetText(timeAgo(sub.UpdatedAt) + "更新")
	}
	card.SetAttribute("class", subscriptionCardClass(sub, activeID))

	toggle.SetAttribute("aria-label", "启用订阅 "+displayName)
	setSubscriptionSwitch(toggle, sub.Enabled)
	suffix := strconv.Itoa(index)
	card.SetAttribute("id", "sub-card-"+suffix)
	toggle.SetAttribute("id", "sub-toggle-"+suffix)
	refresh.SetAttribute("id", "sub-refresh-"+suffix)
	remove.SetAttribute("id", "sub-del-"+suffix)
	m.subscriptionRefreshButtons[sub.ID] = subscriptionRefreshButton{button: refresh, icon: refreshIcon}
	renderSubscriptionPlan(card, sub)
	releaseIDs(name, count, state, refreshIcon)
	return card
}

func subscriptionCardClass(sub core.Subscription, activeID string) string {
	class := "sub-card"
	if sub.Enabled && sub.ID == activeID {
		class += " active"
	}
	if sub.LastError != "" {
		class += " failed"
	}
	return class
}

func setSubscriptionSwitch(toggle displayNode, enabled bool) {
	setSwitch(toggle, enabled)
	title := "启用订阅及其节点"
	if enabled {
		title = "停用订阅及其节点"
	}
	toggle.SetAttribute("title", title)
}

// activeSubscriptionID finds the subscription whose node is currently
// selected, so its card can be highlighted as the one in use.
func (m *Mod) activeSubscriptionID(state core.State) string {
	name := m.activeGroups(state.Settings)[core.GroupName]
	if name == "" {
		return ""
	}
	for _, node := range state.Nodes {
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

func renderSubscriptionPlan(card displayNode, sub core.Subscription) {
	quota, _ := card.FindByID("row-quota")
	track, _ := card.FindByID("row-track")
	fill, _ := card.FindByID("row-plan")
	expiry, _ := card.FindByID("row-expiry")

	used := sub.Upload + sub.Download
	track.SetHidden(sub.TrafficTotal <= 0)
	switch {
	case sub.TrafficTotal > 0:
		quota.SetText(formatQuotaBytes(used) + " / " + formatQuotaBytes(sub.TrafficTotal))
		percent := int(max(0, min(100, 100*float64(used)/float64(sub.TrafficTotal))))
		fill.SetAttribute("style", fmt.Sprintf("width:%d%%", percent))
		if percent > 90 {
			fill.SetAttribute("class", "dead")
		} else if percent > 75 {
			fill.SetAttribute("class", "warn")
		}
	case used > 0:
		quota.SetText("已用 " + formatQuotaBytes(used))
	default:
		quota.SetText("未提供")
	}

	switch {
	case sub.ExpireAt.IsZero():
		expiry.SetText("到期日未提供")
	case sub.ExpireAt.Before(time.Now()):
		expiry.SetText(sub.ExpireAt.Format("2006-01-02") + " 已过期")
		expiry.SetAttribute("class", "sub-expiry sub-alert")
	default:
		expiry.SetText("到期日  " + sub.ExpireAt.Format("2006-01-02"))
	}
	releaseIDs(quota, track, fill, expiry)
}

func (m *Mod) nodeTestValue(node core.Node) int64 {
	if m.downloadMode {
		return node.DownloadRate
	}
	return int64(node.Delay)
}

func delayText(delay int, untested string) string {
	switch {
	case delay == 0:
		return untested
	case delay < 0:
		return "超时"
	default:
		return strconv.Itoa(delay) + " ms"
	}
}

func downloadText(rate int64, untested string) string {
	switch {
	case rate == 0:
		return untested
	case rate < 0:
		return "失败"
	default:
		return formatBytes(rate) + "/s"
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
		return "delay medium"
	default:
		return "delay slow"
	}
}

// ratePeak is the shared scale for the sidebar curves and the overview chart.
// zashboard's 60 kB/s floor keeps idle traffic at the baseline.
func ratePeak(samples []core.HistorySample) int64 {
	peak := core.RateFloor
	for _, sample := range samples {
		if sample.Up > peak {
			peak = sample.Up
		}
		if sample.Down > peak {
			peak = sample.Down
		}
	}
	return peak
}

type rateColumn struct {
	bar, up, down displayNode
}

// renderRateChart paints the rolling rate history as a column chart. Columns
// come from the engine's history ring; the newest sample is the rightmost.
func (m *Mod) renderRateChart(status core.Status) {
	chart, ok := m.document.FindByID("rate-chart")
	if !ok {
		return
	}
	column, hasTemplate := m.templates["chart-column-template"]
	if !hasTemplate {
		return
	}
	start := time.Now().Add(-core.HistorySpan)
	samples := status.History
	for len(samples) > 0 && samples[0].At.Before(start) {
		samples = samples[1:]
	}
	peak := ratePeak(samples)
	used := 0
	for _, sample := range samples {
		if sample.Up == 0 && sample.Down == 0 {
			continue
		}
		if used == len(m.rateColumns) {
			bar := column.Clone()
			up, _ := bar.FindByID("bar-up")
			down, _ := bar.FindByID("bar-down")
			releaseIDs(bar, up, down)
			chart.Append(bar)
			m.rateColumns = append(m.rateColumns, rateColumn{bar, up, down})
		}
		pair := m.rateColumns[used]
		used++
		// Each pair represents one second. Anchor the newest pair inside the plot.
		right := max(0, 100*(1-sample.At.Sub(start).Seconds()/core.HistorySpan.Seconds()))
		pair.bar.SetAttribute("style", fmt.Sprintf("right:%.2f%%", min(98.4, right)))
		pair.up.SetAttribute("style", fmt.Sprintf("height:%.2f%%", float64(sample.Up)/float64(peak)*100))
		pair.down.SetAttribute("style", fmt.Sprintf("height:%.2f%%", float64(sample.Down)/float64(peak)*100))
	}
	for _, extra := range m.rateColumns[used:] {
		extra.bar.Remove()
	}
	clear(m.rateColumns[used:])
	m.rateColumns = m.rateColumns[:used]
	if empty, found := m.document.FindByID("rate-chart-empty"); found {
		empty.SetHidden(used > 0)
	}
	if node, found := m.document.FindByID("rate-chart-max"); found {
		node.SetText("刻度上限 " + formatRate(peak) + "/s")
	}
}

func (m *Mod) refreshStatus() {
	status := m.engine.Snapshot()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	setRate := func(direction, arrow string, rate int64) {
		label := formatRate(rate) + "/s"
		value, unit, _ := strings.Cut(label, " ")
		set(direction+"-rate", arrow+" "+label)
		set("overview-"+direction, value)
		set("overview-"+direction+"-unit", unit)
	}
	setRate("up", "↑", status.UploadRate)
	setRate("down", "↓", status.DownloadRate)
	if m.currentView == "overview" {
		m.renderRateChart(status)
	}
	m.renderRateLines(status)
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
	m.renderSwitch("toggle-sysproxy", status.SystemProxy)
	m.renderTunStatus(status)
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
}

func (m *Mod) setRuleSourceStatus(text string) {
	if node, ok := m.document.FindByID("rule-source-status"); ok {
		node.SetText(text)
	}
	m.setStatus(text)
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
	sources := m.store.Snapshot().RuleSources
	if index < 0 || index >= len(sources) {
		return core.RuleSubscription{}, false
	}
	return sources[index], true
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
	for index, source := range m.store.Snapshot().RuleSources {
		item := m.templates["rule-source-template"].Clone()
		item.RemoveAttribute("id")
		name, _ := item.FindByID("source-name")
		name.SetText(source.Name)
		name.SetAttribute("title", source.URL)
		count, _ := item.FindByID("source-count")
		label := fmt.Sprintf("%d 条", len(source.Rules))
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
		node.SetText(fmt.Sprintf("内核规则提供者 %d 个 · 共 %d 条规则：%s", len(providers), total, strings.Join(names, "、 ")))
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
			label := entry.Name
			if entry.Hint != "" {
				label += " " + entry.Hint
			}
			option.SetText(label)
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
		node.SetText(text)
	}
}

// ruleRow is one rendered line of the merged rule list.
type ruleRow struct {
	root    displayNode
	order   displayNode
	kind    displayNode
	details displayNode
	origin  displayNode
	del     displayNode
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

func (m *Mod) positionContextMenu(menu displayNode, x, y, height float32) {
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
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(value)
		}
	}
	allEntries := m.store.RuleEntries()
	m.renderRuleTypeFilter(allEntries)
	entries := m.visibleRuleEntries(allEntries)
	m.closeRuleMenu()
	m.selectedRule = -1
	m.rules.reset(entries)
	m.renderRuleRows()
	if empty, ok := m.document.FindByID("rule-empty"); ok {
		text := "还没有规则"
		if strings.TrimSpace(m.ruleQuery) != "" {
			text = "没有匹配的规则"
		}
		empty.SetText(text)
		empty.SetHidden(len(entries) > 0)
	}
	total := len(allEntries)
	if total == len(entries) {
		set("rule-list-count", strconv.Itoa(len(entries))+" 条")
		return
	}
	set("rule-list-count", fmt.Sprintf("%d / %d 条", len(entries), total))
}

// renderRuleTypeFilter fills the type dropdown with every rule kind currently
// on the table and keeps the chosen one selected across redraws.
func (m *Mod) renderRuleTypeFilter(entries []core.RuleEntry) {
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
func ruleKinds(entries []core.RuleEntry) []string {
	seen := map[string]bool{}
	kinds := make([]string, 0, 8)
	for _, entry := range entries {
		kind := entry.Kind()
		if kind == "" || seen[kind] {
			continue
		}
		seen[kind] = true
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

// visibleRuleEntries applies the search box and the type dropdown to the whole
// rule table. The query is matched case-insensitively against the rendered
// line, so typing a type, a payload, an outbound or an origin all work.
func (m *Mod) visibleRuleEntries(entries []core.RuleEntry) []core.RuleEntry {
	query := strings.ToLower(strings.TrimSpace(m.ruleQuery))
	if query == "" && m.ruleTypeFilter == "" {
		return entries
	}
	terms := strings.Fields(query)
	var filtered []core.RuleEntry
	for _, entry := range entries {
		if m.ruleTypeFilter != "" && entry.Kind() != m.ruleTypeFilter {
			continue
		}
		if query == "" {
			filtered = append(filtered, entry)
			continue
		}
		haystack := strings.ToLower(entry.Rule + " " + entry.Source + " " + entry.Origin)
		matched := true
		for _, term := range terms {
			if !strings.Contains(haystack, term) {
				matched = false
				break
			}
		}
		if matched {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func (m *Mod) ruleRow(index int, entry core.RuleEntry) displayNode {
	item := ruleRow{root: m.templates["rule-row-template"].Clone()}
	item.order, _ = item.root.FindByID("rule-order")
	item.kind, _ = item.root.FindByID("rule-kind")
	item.details, _ = item.root.FindByID("rule-details")
	item.origin, _ = item.root.FindByID("rule-origin")
	item.del, _ = item.root.FindByID("rule-delete")

	kind, details, _ := strings.Cut(entry.Rule, ",")
	kind = strings.TrimSpace(kind)
	item.order.SetText(strconv.Itoa(index + 1))
	item.kind.SetText(kind)
	item.details.SetText(strings.TrimSpace(details))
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
	}
	item.origin.SetText(label)
	item.root.RemoveAttribute("id")
	item.details.SetAttribute("title", entry.Rule)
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

// formatBytes uses zashboard's decimal prettyBytesHelper notation for totals.
func formatBytes(value int64) string {
	return formatByteCount(value, 1000, []string{"B", "kB", "MB", "GB", "TB", "PB"})
}

func formatQuotaBytes(value int64) string {
	return formatByteCount(value, 1024, []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"})
}

func formatByteCount(value int64, base float64, units []string) string {
	if value <= 0 {
		return "0 B"
	}
	scaled := float64(value)
	index := 0
	for scaled >= base && index < len(units)-1 {
		scaled /= base
		index++
	}
	digits := 1
	if index == 0 {
		digits = 0
	}
	return strconv.FormatFloat(scaled, 'f', digits, 64) + " " + units[index]
}

// formatRate uses zashboard's prettySpeedHelper notation: rates under 1 kB/s
// are rendered as fractional kB, while larger ones use decimal byte units.
func formatRate(value int64) string {
	if value <= 0 {
		return "0.0 kB"
	}
	if value < 1000 {
		return strconv.FormatFloat(float64(value)/1000, 'f', 1, 64) + " kB"
	}
	return formatBytes(value)
}
