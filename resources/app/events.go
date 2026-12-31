package app

import (
	"net/url"
	"strconv"
	"strings"

	"gclash/core"
	"gclash/internal/desktop"
)

func (m *Mod) onClick(id string) error {
	if m.operation.task != nil || m.session.SettingsTask != nil {
		m.operationClick(id)
		return nil
	}
	if m.tools.page != "" {
		m.toolClick(id)
		return nil
	}
	if page, ok := strings.CutPrefix(id, "open-"); ok && toolTitles[page] != "" {
		m.openTool(page)
		return nil
	}
	if m.profile.mode != "" {
		m.profileClick(id)
		return nil
	}
	if m.groupTools.name != "" {
		m.onGroupToolsClick(id)
		return nil
	}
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
	if key, ok := strings.CutPrefix(id, "overview-level-"); ok {
		if i, err := strconv.Atoi(key); err == nil && i >= 0 && i < len(m.overviewPath) && m.currentView == "overview" {
			m.overviewLevel = m.overviewPath[i].Name
			m.renderOverviewProxy()
		}
		return nil
	}
	if key, ok := strings.CutPrefix(id, "overview-pick-"); ok {
		member, source, _ := strings.Cut(key, "|")
		name, nameErr := url.PathUnescape(member)
		nodeID, idErr := url.PathUnescape(source)
		if nameErr == nil && idErr == nil {
			m.pickOverviewNode(name, nodeID)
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
		if m.session.TunResult == nil {
			m.openNetworkSettings("tun")
		}
		return nil
	case "overview-sort", "overview-ping", "overview-download":
		group := m.overviewCards.proxy
		if m.currentView != "overview" || group.Name == "" {
			return nil
		}
		if id == "overview-sort" {
			m.overviewSort = (m.overviewSort + 1) % len(nodeSortOptions)
			m.persistUI()
		} else {
			m.testGroup(nodeGroup{Label: group.Name, Proxy: group, Nodes: m.overviewCards.nodes}, id == "overview-download")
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
	case "network-override":
		m.openProfile("override", "", nil)
		return nil
	case "sub-local":
		m.openProfile("local", "", nil)
		return nil
	case "sub-advanced":
		m.openProfile("remote", "", nil)
		return nil
	case "sub-add":
		m.addSubscription()
	case "sub-refresh-all":
		m.refreshAll()
	case "rule-add":
		m.openRuleDialog(-1, "DOMAIN-SUFFIX", "")
	case "rule-sources-toggle":
		panel, _ := m.document.FindByID("rule-sources")
		toggle, _ := m.document.FindByID(id)
		m.ruleSourcesOpen = !m.ruleSourcesOpen
		panel.SetHidden(!m.ruleSourcesOpen)
		toggle.SetAttribute("aria-expanded", strconv.FormatBool(m.ruleSourcesOpen))
		if m.ruleSourcesOpen {
			m.renderRuleProviderStatus()
		}
		return nil
	case "rule-source-add":
		m.addRuleSource()
	case "rule-search-clear":
		m.ruleQuery = ""
		m.ruleTypeFilter = ""
		if node, ok := m.document.FindByID("rule-search"); ok {
			node.SetAttribute("value", "")
		}
		if node, ok := m.document.FindByID("rule-type-filter"); ok {
			node.SetSelectedIndex(0)
		}
		m.filterRules()
	case "rule-dialog-close", "rule-dialog-cancel":
		m.closeRuleDialog()
	case "rule-dialog-save":
		m.saveRuleDialog()
	case "settings-tab-general", "settings-tab-network", "settings-tab-core":
		m.settingsTab = strings.TrimPrefix(id, "settings-tab-")
		m.renderSettingsSection()
		return nil
	case "set-save":
		m.saveSettings()
		return nil
	case "core-refresh":
		m.redetectCore()
	case "log-pause":
		m.logPaused = !m.logPaused
		m.renderLogs()
	case "traffic-pause":
		m.trafficPaused = !m.trafficPaused
		m.renderTraffic()
	case "traffic-add-rule":
		m.hideControl("traffic-dialog", true)
		m.openRuleDialog(-1, m.connectionKind, m.connectionValue)
	case "traffic-dialog-close":
		if dialog, ok := m.document.FindByID("traffic-dialog"); ok {
			dialog.SetHidden(true)
		}
	case "node-hide-unavailable":
		m.hideUnavailable = !m.hideUnavailable
		m.renderNodeList()
		m.persistUI()
	case "dns-query":
		m.setPageStatus("dns-result", "正在查询 DNS…")
		name, kind := m.dnsName, m.dnsType
		go func() {
			answers, err := m.engine.QueryDNS(name, kind)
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
		err := m.engine.CloseAllConnections()
		m.renderTraffic()
		if err != nil {
			m.setStatus(err.Error())
		}
	case "core-restart":
		m.startOperation(desktop.RestartCore, m.engine.RestartCore)
		return nil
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
	case "desk-silent", "desk-speed":
		m.updateDesktop(id, "")
		return nil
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
		m.settingsEdited()
		return nil
	case "set-ipv6":
		m.setIPv6 = !m.setIPv6
		m.renderSwitch("set-ipv6", m.setIPv6)
		m.settingsEdited()
		return nil
	case "set-follow":
		m.setFollow = !m.setFollow
		m.renderSwitch("set-follow", m.setFollow)
		m.settingsEdited()
		return nil
	case "set-auto-delay":
		m.setAutoDelay = !m.setAutoDelay
		m.renderAutoDelaySwitch()
		m.settingsEdited()
		return nil
	case "set-auto-close":
		m.setAutoClose = !m.setAutoClose
		m.renderSwitch("set-auto-close", m.setAutoClose)
		m.settingsEdited()
		return nil
	case "set-unified":
		m.setUnified = !m.setUnified
		m.renderSwitch("set-unified", m.setUnified)
		m.settingsEdited()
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
			if group, err := url.PathUnescape(parts[0]); err == nil {
				m.pickNodeByID(group, parts[1])
			}
		}
		return false
	case id == "node-menu-delete":
		m.deleteNodeFromMenu()
	case id == "node-menu-test":
		nodeID, group := m.nodeMenuID, m.nodeMenuGroup
		m.closeNodeMenu()
		m.testNodeByID(url.PathEscape(group), nodeID, m.downloadMode)
	case strings.HasPrefix(id, "group-options-"):
		for _, g := range m.displayedGroups() {
			if groupSlug(g.Label) == strings.TrimPrefix(id, "group-options-") {
				m.openGroupTools(g)
				break
			}
		}
		return false
	case strings.HasPrefix(id, "group-toggle-"):
		m.toggleGroup(strings.TrimPrefix(id, "group-toggle-"))
	case strings.HasPrefix(id, "group-current-"):
		m.locateCurrent(strings.TrimPrefix(id, "group-current-"))
		return false
	case strings.HasPrefix(id, "group-sort-"):
		m.cycleGroupSort(strings.TrimPrefix(id, "group-sort-"))
	case strings.HasPrefix(id, "group-ping-"), strings.HasPrefix(id, "group-download-"):
		action, slug, _ := strings.Cut(strings.TrimPrefix(id, "group-"), "-")
		for _, group := range m.displayedGroups() {
			if groupSlug(group.Label) == slug {
				m.testGroup(group, action == "download")
				break
			}
		}
	case id == "node-toggle-all":
		m.toggleAllGroups()
	case strings.HasPrefix(id, "sub-edit-"):
		m.editSubscription(indexSuffix(id, "sub-edit-"), false)
	case strings.HasPrefix(id, "sub-override-"):
		m.editSubscription(indexSuffix(id, "sub-override-"), true)
	case strings.HasPrefix(id, "sub-refresh-"):
		m.refreshSubscription(indexSuffix(id, "sub-refresh-"))
	case strings.HasPrefix(id, "sub-del-"):
		m.deleteSubscription(indexSuffix(id, "sub-del-"))
	case strings.HasPrefix(id, "traffic-info-"):
		m.showConnectionDetails(strings.TrimPrefix(id, "traffic-info-"))
	case strings.HasPrefix(id, "traffic-close-"):
		err := m.engine.CloseConnection(strings.TrimPrefix(id, "traffic-close-"))
		m.renderTraffic()
		if err != nil {
			m.setStatus(err.Error())
		}
	case strings.HasPrefix(id, "rule-source-delete-"):
		m.deleteRuleSource(indexSuffix(id, "rule-source-delete-"))
	case strings.HasPrefix(id, "rule-source-refresh-"):
		m.refreshRuleSource(indexSuffix(id, "rule-source-refresh-"))
	case strings.HasPrefix(id, "extrarule-del-"):
		m.deleteExtraRule(indexSuffix(id, "extrarule-del-"))
	case strings.HasPrefix(id, "rule-menu-"):
		m.ruleMenuAction(id)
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
	if m.tools.page != "" {
		m.tools.confirm = ""
		m.tools.fields[id] = value
		if id == "dav-url" || id == "dav-user" {
			m.toolChoices("dav-files", nil, nil, "")
		}
		if id == "provider-choice" {
			m.showProvider()
		}
		return
	}
	if m.profile.mode != "" {
		if _, ok := m.profile.fields[id]; ok {
			m.profile.fields[id] = value
		}
		return
	}
	if m.groupTools.name != "" {
		switch id {
		case "group-filter":
			m.groupTools.options.Filter.Query = value
		case "group-url":
			m.groupTools.testURL = value
		}
		return
	}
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
		m.searchFolds = nil
		if strings.TrimSpace(value) != "" {
			m.searchFolds = make(map[string]bool)
		}
		m.renderNodeList()
	case "dns-name":
		m.dnsName = value
	case "dns-type":
		m.dnsType = value
	case "tun-stack":
		m.setTunStack(value)
	case "overview-group":
		if m.settings.Mode == core.ModeRule {
			m.overviewLevel = ""
			m.overviewGroup = value
			m.setOverviewProxyError("")
			m.renderOverviewProxy()
			m.persistUI()
		}
	case "desk-language", "desk-accent":
		m.updateDesktop(id, value)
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
	case "rule-position":
		m.rulePosition = value
	case "rule-content":
		m.ruleContentDraft = value
	case "rule-source-url":
		m.ruleSourceURL = value
	case "rule-search":
		m.ruleQuery = value
		m.filterRules()
	case "rule-type-filter":
		m.ruleTypeFilter = value
		m.filterRules()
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
	case "set-auto-delay-minutes":
		m.setAutoDelayMinutes = value
	case "set-timeout":
		m.setTimeout = value
	case "set-core":
		m.setCore = value
	}
	if strings.HasPrefix(id, "set-") {
		m.settingsEdited()
	}
}
