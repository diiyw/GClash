// Package app implements the GClash desktop UI as an Onix HTML module.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"gclash/core"
	"gclash/internal/desktop"
	"gclash/internal/emoji"
	"gclash/internal/logview"

	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene"
	onixtext "github.com/onix-engine/onix/text"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// Mod owns the UI state of one GClash window.
type Mod struct {
	localized bool
	tools     toolDialog
	operation operationDialog
	session   *desktop.Session
	store     *core.Store
	engine    *core.Engine
	ratePlot  ratePlot
	appUpdate appUpdate

	document  module.HTMLNode
	templates map[string]module.HTMLNode
	lists     map[string]module.HTMLNode
	viewport  scene.ViewportSize

	// Drafts hold authored input values between HTML change events.
	profile                         profileEditor
	host                            *module.Host
	ruleEditing, ruleDragging       int
	ruleDialogOpen                  bool
	ruleOptions                     []rulePolicy
	ruleSuffix, rulePosition        string
	connectionKind, connectionValue string
	draftSubURL                     string
	draftRuleType                   string
	draftRulePolicy                 string
	draftNodes                      string
	nodeImportOpen                  bool
	// ruleContentDraft holds the add-rule dialog's content input.
	ruleContentDraft string
	// ruleQuery is the rules page search box value, lower-cased on use.
	ruleQuery         string
	nodeQuery         string
	groupTools        groupTools
	groupOptions      map[string]groupOptions
	overviewSort      int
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
	ruleSourcesOpen   bool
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
	reveal     *groupReveal
	nodeScroll nodeScrollState
	// nodeMenuID is the node the open context menu acts on, "" for none.
	nodeMenuID    string
	nodeMenuGroup string

	settingsTab         string
	settings            core.Settings
	profileIDs          []string
	setPort             string
	setControl          string
	setSecret           string
	setLog              string
	setTestURL          string
	setTimeout          string
	setCore             string
	setAllowLan         bool
	setIPv6             bool
	setUnified          bool
	setFollow           bool
	setAutoClose        bool
	setAutoDelay        bool
	setAutoDelayMinutes string
	autoDelay           autoDelayCheck
	networkDraft        networkSettingsDraft
	wakeTun             func()

	// currentView is the visible page, used to skip work for hidden views.
	currentView string
	// overviewGroup is the preferred group in rule mode.
	overviewGroup  string
	overviewCards  cardGrid
	overviewLevel  string
	overviewPath   []core.CoreProxy
	proxyView      core.ProxyView
	liveProxies    map[string]core.CoreProxy
	groupRevision  uint64
	viewRevision   uint64
	ruleRevision   uint64
	ruleUsage      core.RuleUsage
	groupCheck     <-chan proxyRefresh
	pendingPicks   []*pendingPick
	lastGroupCheck time.Time
	// logSource filters the log view: "all", "core" or "gui".
	logText             logview.Text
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
	testGroupName   string
	delays          map[delayKey]delayEntry
	nextDelayExpiry time.Time
	discardTest     bool
	testStatus      string
	testNodes       map[string]string
	testCancel      context.CancelFunc
	testDone        chan struct{}
	testSeen        int
	lastTestTick    time.Time
	// collapsed records which node groups the user folded away. The key is the
	// group label, so a collapse survives a redraw.
	collapsed   map[string]bool
	searchFolds map[string]bool // temporary while the page-wide search is active

	mu       sync.Mutex
	lastTick time.Time

	subscriptionRefreshButtons map[string]subscriptionRefreshButton
	testResults                chan nodeTestResult
	testProgress               chan [2]int
}

// AutoInstallEnv disables the automatic core download when set to "0".
const AutoInstallEnv = "GCLASH_NO_AUTO_INSTALL"

// Install builds the UI and starts the engine with the persisted settings.
func (m *Mod) Install(c *module.Context) error {
	m.host = c.Host()
	m.ruleEditing, m.ruleDragging = -1, -1
	m.selectedRule, m.ruleMenuRow = -1, -1
	m.updateWindowLayout(c)
	// Scrollbars occupy layout space (classic mode) instead of overlaying the
	// content, so long lists never hide their trailing text under the bar.
	if surface, ok := c.Get[htmlui.Surface](c.Root()); ok {
		surface.ReserveScrollbarSpace = true
		surface.Font = onixtext.DefaultFont()
		if surface.Font == nil {
			return errors.New("gclash: no usable system UI font found")
		}
		if surface.Images != nil {
			m.ratePlot.assets = surface.Images.Provider
		}
		surface.Images = &htmlui.Images{Provider: &m.ratePlot}
		if err := c.Set(c.Root(), surface); err != nil {
			return err
		}
	}
	document, err := module.HTML(c, c.Root())
	if err != nil {
		return err
	}
	m.document = document
	if err := c.Set(c.Root(), &m.logText); err != nil {
		return err
	}
	m.session, err = desktop.Attach()
	if err != nil {
		return err
	}
	m.store, m.engine = m.session.Store, m.session.Engine
	if err := m.initTitlebar(c.Host()); err != nil {
		return err
	}
	if host := c.Host(); host != nil {
		m.wakeTun = host.RequestRender
	}
	m.settings, m.profileIDs = m.store.SelectionSnapshot()
	m.applySettingsDraft(m.settings)
	m.restoreUI()

	m.subscriptionRefreshButtons = make(map[string]subscriptionRefreshButton)
	m.testResults = make(chan nodeTestResult, 1)
	m.dnsResults = make(chan dnsResult, 1)
	m.ruleSourceResults = make(chan ruleSourceResult, 4)
	m.dnsType = "A"
	m.templates = make(map[string]module.HTMLNode, 5)
	m.lists = make(map[string]module.HTMLNode, 4)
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
	for _, id := range []string{"dialog-option-template", "rule-type-option-template", "list-empty-template", "overview-level-template"} {
		option, ok := document.FindByID(id)
		if !ok {
			return fmt.Errorf("gclash: missing template %q", id)
		}
		m.templates[id] = option
	}
	if !m.session.Started {
		// Reuse the detected version when reopening the UI.
		if version, err := m.engine.DetectVersion(); err == nil {
			m.session.CoreVersion = version
		} else {
			m.engine.Log("warning", "%v", err)
		}
	}
	m.renderCoreVersion()
	if node, ok := document.FindByID("config-path"); ok {
		node.SetText(emoji.Display("配置：" + m.store.Path()))
		node.SetAttribute("title", m.store.Path())
	}
	m.showView("overview")

	// Reopening the UI must not reload mihomo or interrupt active connections.
	if !m.session.Started {
		m.session.Started = true
		if err := m.engine.Apply(); err != nil {
			m.setOverviewProxyError("内核启动失败：" + err.Error())
		}
		if m.engine.Enabled && m.engine.MissingCore() && os.Getenv(AutoInstallEnv) != "0" {
			m.installCore()
		}
		go m.session.RefreshSources()
	}
	// The startup update check can now retry through the applied mixed port.
	m.initAppUpdate(c)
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
	m.finishPicks()
	m.finishProfileEdit()
	m.finishTool()
	m.pollOperation()
	switch m.currentView {
	case "rules":
		m.refreshRuleRows(c.Content())
	case "overview", "nodes":
		if !m.nextDelayExpiry.IsZero() && !time.Now().Before(m.nextDelayExpiry) {
			m.nextDelayExpiry = time.Time{}
			m.renderNodeList()
			m.renderOverviewProxy()
		}
		m.refreshCards(c.Content())
		m.refreshGroupChoices()
	}
	m.pollAutoDelay()
	m.pollAppUpdate()
	m.pollTunAction()
	drained := m.session.TrayChanged
	if drained {
		m.session.TrayChanged = false
		m.setOverviewProxyError(m.session.TrayError)
		m.refreshStatus()
	}
	rulesChanged := drained
	m.pollRulePointer(c)
	m.pollNodePointer(c)
	for len(m.session.FetchResults) > 0 {
		result := <-m.session.FetchResults
		drained = true
		rulesChanged = true
		if result.Err != nil {
			m.setPageStatus("sub-status", "订阅更新失败："+result.Err.Error())
			continue
		}
		m.setPageStatus("sub-status", fmt.Sprintf("%s 更新完成，共 %d 个节点", result.Name, result.Nodes))
	}
	if rulesChanged {
		m.syncProfileRoot()
	}
	for len(m.session.InstallResults) > 0 {
		m.finishInstall(<-m.session.InstallResults)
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
			node.SetText(text)
		}
	}
	if m.testing {
		m.tickTesting()
	}
	if m.session.Installing {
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
	return nil
}

func (m *Mod) initTitlebar(host *module.Host) error {
	bar, ok := m.document.FindByID("titlebar")
	if !ok {
		return errors.New("gclash: missing titlebar")
	}
	if m.session.MinimizeOnClose {
		// Without a tray the taskbar is the only way to restore the window.
		if host != nil && host.OnCloseRequested != nil && host.Minimize != nil {
			host.OnCloseRequested(func() bool {
				host.Minimize()
				return false
			})
		}
		if button, ok := m.document.FindByID("app-quit"); ok {
			button.SetHidden(false)
		}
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

// Destroy releases window resources. The desktop owns the running core.
func (m *Mod) Destroy(c *module.Context) error {
	if m.tools.cancel != nil {
		m.tools.cancel()
	}
	if m.profile.cancel != nil {
		m.profile.cancel()
	}
	if m.nodeScroll.dirty {
		m.persistUI()
	}
	if host := c.Host(); host != nil && host.SetWindowDragRegion != nil {
		host.SetWindowDragRegion(nil)
	}
	m.autoDelay.stop()
	if m.appUpdate.cancel != nil {
		m.appUpdate.cancel()
	}
	if m.testCancel != nil {
		m.testCancel()
	}
	var err error
	if m.session != nil {
		err = m.session.Detach()
	}
	if m.testDone != nil {
		<-m.testDone
	}
	return errors.Join(err, m.ratePlot.texture.Dispose(), m.logText.Dispose())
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
	if event.HTMLKind != htmlui.EventClick && (m.session.SettingsTask != nil || m.operation.task != nil) {
		return nil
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
				if m.session.MinimizeOnClose {
					action = host.Minimize
				}
			case "app-quit":
				action = m.session.Quit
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
		switch event.HTMLID {
		case "overview-group", "tun-stack", "desk-language", "desk-accent":
			return nil
		}
		fallthrough
	case htmlui.EventChange:
		m.onChange(event.HTMLID, event.Value)
	}
	return nil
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
	if controlID == "dav-key" || controlID == "dav-password" {
		templateID = "password-template"
	}
	if controlID == "net-pac-script" {
		templateID = "profile-yaml-template"
	}
	if controlID == "node-input" || controlID == "profile-yaml" {
		templateID = controlID + "-template"
	}
	template, ok := m.document.FindByID(templateID)
	if !ok {
		return
	}
	fresh := template.Clone()
	fresh.SetAttribute("id", controlID)
	fresh.SetAttribute("placeholder", m.tr(placeholder))
	slot.Clear()
	slot.Append(fresh)
}

// Feedback belongs to the action's page, even if a background task finishes
// after navigating away. Core installation also has a persistent banner.
func (m *Mod) setPageStatus(id, text string) {
	if node, ok := m.document.FindByID(id); ok {
		node.SetText(emoji.Display(m.tr(text)))
	}
}

func (m *Mod) setStatus(text string) {
	switch m.currentView {
	case "subscriptions":
		m.setPageStatus("sub-status", text)
	case "nodes":
		m.setPageStatus("node-status", text)
	case "rules":
		m.setPageStatus("rule-status", text)
	case "traffic":
		m.setPageStatus("traffic-hint", text)
	case "settings":
		m.setPageStatus("set-status", text)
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

func (m *Mod) renderCounters() {
	nodes, subscriptions := m.store.Counts()
	if node, ok := m.document.FindByID("node-count"); ok {
		node.SetText(fmt.Sprintf(m.tr("%d 个节点"), nodes))
	}
	if node, ok := m.document.FindByID("sub-count"); ok {
		node.SetText(fmt.Sprintf(m.tr("%d 个订阅"), subscriptions))
	}
}

func setDisabled(button module.HTMLNode, disabled bool) {
	if disabled {
		button.SetAttribute("disabled", "")
	} else {
		button.RemoveAttribute("disabled")
	}
}

// releaseIDs clears the template ids a clone inherited. Rows repeat in the
// document, so leaving the ids in place would make FindByID ambiguous.
func releaseIDs(nodes ...module.HTMLNode) {
	for _, node := range nodes {
		node.RemoveAttribute("id")
	}
}

// messageRow spans the result grid without exposing inactive row controls.
func (m *Mod) messageRow(text string) module.HTMLNode {
	item := m.templates["list-empty-template"].Clone()
	item.RemoveAttribute("id")
	item.SetText(emoji.Display(text))
	return item
}
