package app

import (
	"reflect"
	"slices"
	"time"

	"gclash/core"
)

type proxyRefresh struct {
	revision, config uint64
	proxies          map[string]core.CoreProxy
	rules            *core.RuleUsage
}

func (m *Mod) readGroups(state core.State) core.ProxyView {
	revision := m.engine.RoutingRevision()
	config := m.engine.ConfigRevision()
	if m.lastGroupCheck.IsZero() || m.groupRevision != revision || m.viewRevision != config {
		m.liveProxies = m.engine.LiveProxies()
		m.lastGroupCheck = time.Now()
		m.groupRevision = revision
		m.viewRevision = config
	}
	m.proxyView = state.ProxyView(m.liveProxies)
	return m.proxyView
}

func (m *Mod) overviewUsage() core.RuleUsage {
	if revision := m.engine.ConfigRevision(); revision != m.ruleRevision || m.ruleUsage.Counts == nil {
		m.ruleUsage = core.CountRuleTargets(m.engine.CoreRules())
		m.ruleRevision = revision
	}
	return m.ruleUsage
}

func (m *Mod) memberLabel(name string) string {
	label := core.ProxyLabel(name)
	for _, level := range m.proxyView.Path(m.proxyView.ByName[name]) {
		if level.Now != "" && slices.Contains(level.All, level.Now) {
			label += " → " + core.ProxyLabel(level.Now)
		}
	}
	return label
}

func proxyViewChanged(before, after map[string]core.CoreProxy) bool {
	if len(before) != len(after) {
		return true
	}
	for name, p := range after {
		old, ok := before[name]
		if !ok || p.Now != old.Now || p.Fixed != old.Fixed || p.Hidden != old.Hidden || p.Type != old.Type ||
			p.TestURL != old.TestURL || !slices.Equal(p.All, old.All) || !slices.Equal(p.History, old.History) || !reflect.DeepEqual(p.ProviderMembers, old.ProviderMembers) {
			return true
		}
	}
	return false
}

// Health checks and late providers can change members without a click. A
// result started before a selection or reload must not overwrite the new view.
func (m *Mod) refreshGroupChoices() {
	if m.groupCheck != nil {
		select {
		case result := <-m.groupCheck:
			m.groupCheck = nil
			if result.revision != m.engine.RoutingRevision() || result.config != m.engine.ConfigRevision() {
				return
			}
			redraw := false
			if result.rules != nil {
				m.ruleUsage, m.ruleRevision = *result.rules, result.config
				redraw = true
			}
			m.groupRevision = result.revision
			if len(result.proxies) > 0 && (m.viewRevision != result.config || proxyViewChanged(m.liveProxies, result.proxies)) {
				m.liveProxies = result.proxies
				m.viewRevision = result.config
				m.engine.NotifyProxyChange()
				m.groupRevision++
				redraw = true
			}
			if redraw {
				m.renderNodeList()
				m.renderOverviewProxy()
			}
		default:
		}
		return
	}
	engine := m.engine
	revision := engine.RoutingRevision()
	if !engine.Enabled || !engine.ProcessAlive() || (revision == m.groupRevision && time.Since(m.lastGroupCheck) < 15*time.Second) {
		return
	}
	m.lastGroupCheck = time.Now()
	result := make(chan proxyRefresh, 1)
	m.groupCheck = result
	config := engine.ConfigRevision()
	// The API can become reachable before /rules is ready. Retry an empty
	// lookup with the normal background check, even if no proxy has changed.
	needRules := m.currentView == "overview" && m.settings.Mode == core.ModeRule && (m.ruleRevision != config || len(m.ruleUsage.Counts) == 0)
	go func() {
		update := proxyRefresh{revision: revision, config: config, proxies: engine.LiveProxies()}
		if needRules {
			if rules := engine.CoreRules(); len(rules) != 0 {
				usage := core.CountRuleTargets(rules)
				update.rules = &usage
			}
		}
		result <- update
	}()
}

// A card click queues the controller write and its parent lookup off the UI thread.
// Requests for a given group execute in click order. Closing done publishes the
// result without requiring a running window to receive it.
type pendingPick struct {
	group, name, view string
	revision          uint64
	done              chan struct{}
	proxy             core.CoreProxy
	err               error
}

func (m *Mod) pickMember(group core.CoreProxy, name string) {
	engine := m.engine
	// A reload may have finished after the card was painted but before its
	// click was dispatched. Use the displayed table's revision.
	request := &pendingPick{group: group.Name, name: name, view: m.currentView, revision: m.viewRevision, done: make(chan struct{})}
	var previous <-chan struct{}
	for _, pending := range m.pendingPicks {
		if pending.group == group.Name {
			previous = pending.done
		}
	}
	m.pendingPicks = append(m.pendingPicks, request)
	run := func() {
		if previous != nil {
			<-previous
		}
		request.proxy, request.err = engine.PickDisplayed(group, name, request.revision)
		close(request.done)
	}
	if previous != nil || engine.Enabled && engine.ProcessAlive() {
		go run()
		return
	}
	run()
	m.finishPicks()
}

func (m *Mod) finishPicks() {
	if len(m.pendingPicks) == 0 {
		return
	}
	waiting := m.pendingPicks[:0]
	changed := false
	for _, pick := range m.pendingPicks {
		select {
		case <-pick.done:
			changed = true
			if pick.revision != m.engine.ConfigRevision() {
				continue
			}
			m.settings = m.store.SettingsSnapshot()
			if pick.view == "overview" {
				if pick.err != nil {
					m.setOverviewProxyError("切换节点失败：" + pick.err.Error())
				} else {
					m.setOverviewProxyError("")
					if m.overviewCards.proxy.Name == pick.group {
						m.overviewLevel = ""
					}
				}
			} else if pick.err != nil {
				m.setPageStatus("node-status", pick.err.Error())
			} else if m.currentView == "nodes" {
				m.reportPickedNode(pick.group, pick.name, pick.proxy)
			}
		default:
			waiting = append(waiting, pick)
		}
	}
	clear(m.pendingPicks[len(waiting):])
	m.pendingPicks = waiting
	if changed {
		m.renderNodeList()
		m.renderOverviewProxy()
	}
}
