package app

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gclash/core"
	"gclash/internal/desktop"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix/module"
)

type subscriptionRefreshButton struct {
	button  module.HTMLNode
	icon    module.HTMLNode
	started time.Time
}

func (m *Mod) addSubscription() {
	url := strings.TrimSpace(m.draftSubURL)
	if url == "" {
		m.setStatus("请填写订阅地址")
		return
	}
	// The label starts as the file name in the URL and switches to the one the
	// server reports once the first download finishes.
	sub := core.Subscription{Name: core.SubscriptionName(url), URL: url, Enabled: true, Interval: 24}
	if _, err := m.store.AddSubscription(sub); err != nil {
		m.setStatus("添加订阅失败：" + err.Error())
		return
	}
	m.draftSubURL = ""
	m.resetInput("sub-url-slot", "sub-url", "订阅地址 https://example.com/sub")
	m.setStatus("订阅已添加，正在拉取…")
	subs := m.store.SubscriptionSummaries()
	if len(subs) > 0 {
		m.startRefresh(subs[len(subs)-1])
	}
}

func (m *Mod) refreshAll() {
	subs := m.store.SubscriptionSummaries()
	if len(subs) == 0 {
		m.setStatus("还没有订阅")
		return
	}
	count := 0
	for _, sub := range subs {
		if sub.URL != "" {
			m.startRefresh(sub)
			count++
		}
	}
	if count == 0 {
		m.setStatus("没有远程订阅")
		return
	}
	m.setStatus(fmt.Sprintf("正在更新 %d 个订阅…", count))
}

func (m *Mod) refreshSubscription(index int) {
	subs := m.store.SubscriptionSummaries()
	if index < 0 || index >= len(subs) {
		return
	}
	sub := subs[index]
	m.startRefresh(sub)
	m.setStatus("正在更新订阅 " + subDisplayName(sub) + "…")
}

// refreshedSubscription returns the stored subscription after a refresh, so the
// status message reports the label the download gave it rather than the one the
// card had before.
func refreshedSubscription(store *core.Store, id string, fallback core.Subscription) core.Subscription {
	for _, sub := range store.SubscriptionSummaries() {
		if sub.ID == id {
			return sub
		}
	}
	return fallback
}

// startRefresh runs one subscription download off the render loop.
func (m *Mod) startRefresh(sub core.Subscription) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*sub.FetchTimeout())
		defer cancel()
		nodes, err := m.engine.RefreshSubscription(ctx, sub.ID)
		select {
		case m.session.FetchResults <- desktop.FetchResult{Name: subDisplayName(refreshedSubscription(m.store, sub.ID, sub)), Nodes: len(nodes), Err: err}:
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
	if err := m.engine.UpdateConfig(func(draft *core.Store) error { return draft.SetSubscriptionEnabled(sub.ID, sub.Enabled) }); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.syncProfileRoot()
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

	m.setStatus("订阅 " + subDisplayName(sub) + " 已" + onOff(sub.Enabled))
}

func (m *Mod) deleteSubscription(index int) {
	subs := m.store.SubscriptionSummaries()
	if index < 0 || index >= len(subs) {
		return
	}
	sub := subs[index]
	if err := m.engine.UpdateConfig(func(draft *core.Store) error { return draft.DeleteSubscription(sub.ID) }); err != nil {
		m.setStatus(err.Error())
		return
	}
	m.syncProfileRoot()

	m.setStatus("已删除订阅 " + sub.Name)
}

// A custom label wins over the name derived from the URL.
func subDisplayName(sub core.Subscription) string {
	if name := strings.TrimSpace(sub.Name); name != "" {
		return name
	}
	if name := core.SubscriptionName(sub.URL); name != "" {
		return name
	}
	return "订阅"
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

func (m *Mod) subscriptionRow(index int, sub core.Subscription, activeID string) module.HTMLNode {
	card := m.templates["sub-template"].Clone()
	name, _ := card.FindByID("row-name")
	count, _ := card.FindByID("row-count")
	state, _ := card.FindByID("row-state")
	toggle, _ := card.FindByID("row-toggle")
	refresh, _ := card.FindByID("row-refresh")
	refreshIcon, _ := card.FindByID("row-refresh-icon")
	remove, _ := card.FindByID("row-delete")

	displayName := subDisplayName(sub)
	name.SetText(emoji.Display(displayName))
	name.SetAttribute("title", displayName)
	summary := fmt.Sprintf(m.tr("%d 个节点"), sub.NodeCount)
	if len(sub.Groups) > 0 {
		summary += fmt.Sprintf(m.tr(" · %d 个策略组"), len(sub.Groups))
	}
	count.SetText(summary)

	switch {
	case sub.LastError != "":
		state.SetText(m.tr("更新失败"))
		state.SetAttribute("class", "sub-alert")
		state.SetAttribute("title", sub.LastError)
	case sub.UpdatedAt.IsZero():
		state.SetText(m.tr("待更新"))
	default:
		if m.settings.Desktop.Language == "en" {
			state.SetText(sub.UpdatedAt.Local().Format("2006-01-02 15:04"))
		} else {
			state.SetText(timeAgo(sub.UpdatedAt) + "更新")
		}
	}
	card.SetAttribute("class", subscriptionCardClass(sub, activeID))

	toggle.SetAttribute("aria-label", "启用订阅 "+displayName)
	setSubscriptionSwitch(toggle, sub.Enabled)
	suffix := strconv.Itoa(index)
	card.SetAttribute("id", "sub-card-"+suffix)
	toggle.SetAttribute("id", "sub-toggle-"+suffix)
	refresh.SetAttribute("id", "sub-refresh-"+suffix)
	remove.SetAttribute("id", "sub-del-"+suffix)
	for _, action := range []struct{ id, label string }{
		{"edit", m.tr("编辑订阅")},
		{"override", m.tr("编辑订阅覆写")},
	} {
		btn, _ := card.FindByID("row-" + action.id)
		btn.SetAttribute("id", "sub-"+action.id+"-"+suffix)
		btn.SetAttribute("title", action.label)
		btn.SetAttribute("aria-label", action.label)
	}
	if sub.URL == "" {
		refresh.SetHidden(true)
		state.SetText(m.tr("本地 YAML"))
	}
	if sub.Description != "" {
		name.SetAttribute("title", displayName+" · "+sub.Description)
	}
	m.subscriptionRefreshButtons[sub.ID] = subscriptionRefreshButton{button: refresh, icon: refreshIcon}
	m.renderSubscriptionPlan(card, sub)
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

func setSubscriptionSwitch(toggle module.HTMLNode, enabled bool) {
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
	name := state.MatchTarget
	switch state.Settings.Mode {
	case core.ModeGlobal:
		name = core.GlobalModeGroup
	case core.ModeDirect:
		return ""
	}
	view := state.ProxyView(m.engine.LiveProxies())
	for _, group := range view.Path(view.ByName[name]) {
		if group.Now == "" || !slices.Contains(group.All, group.Now) {
			return ""
		}
		name = group.Now
		if member, ok := group.ProviderMember(name, 0); ok {
			return state.ProviderSubscription(member.Provider)
		}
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

func (m *Mod) renderSubscriptionPlan(card module.HTMLNode, sub core.Subscription) {
	remaining, _ := card.FindByID("row-remaining")
	remaining.SetText(m.tr("套餐流量"))
	quota, _ := card.FindByID("row-quota")
	track, _ := card.FindByID("row-track")
	fill, _ := card.FindByID("row-plan")
	expiry, _ := card.FindByID("row-expiry")

	used := sub.Upload + sub.Download
	track.SetHidden(sub.TrafficTotal <= 0)
	switch {
	case sub.TrafficTotal > 0:
		remaining.SetText(m.tr("剩余") + " " + formatQuotaBytes(max(0, sub.TrafficTotal-used)))
		detail := m.tr("已用") + " " + formatQuotaBytes(used) + " / " + formatQuotaBytes(sub.TrafficTotal)
		quota.SetText(detail)
		quota.SetAttribute("title", "套餐流量 "+detail)
		percent := int(max(0, min(100, 100*float64(used)/float64(sub.TrafficTotal))))
		fill.SetAttribute("style", fmt.Sprintf("width:%d%%", percent))
		if percent > 90 {
			fill.SetAttribute("class", "dead")
		} else if percent > 75 {
			fill.SetAttribute("class", "warn")
		}
	case used > 0:
		quota.SetText(m.tr("已用") + " " + formatQuotaBytes(used))
	default:
		quota.SetText(m.tr("未提供"))
	}

	switch {
	case sub.ExpireAt.IsZero():
		expiry.SetText(m.tr("到期日未提供"))
	case sub.ExpireAt.Before(time.Now()):
		expiry.SetText(sub.ExpireAt.Format("2006-01-02") + " " + m.tr("已过期"))
		expiry.SetAttribute("class", "sub-expiry sub-alert")
	default:
		expiry.SetText(m.tr("到期日") + "  " + sub.ExpireAt.Format("2006-01-02"))
	}
	releaseIDs(remaining, quota, track, fill, expiry)
}

// A first successful refresh can activate a profile while the window is open.
func (m *Mod) syncProfileRoot() {
	if !slices.Equal(m.profileIDs, m.store.ActiveProfiles()) {
		m.restoreProfileRoot()
	}
}

// Each enabled subscription set has its own preferred overview root.
func (m *Mod) restoreProfileRoot() {
	if m.testCancel != nil {
		m.discardTest = true
		m.testCancel()
	}
	m.autoDelay.stop()
	if m.groupTools.name != "" {
		m.closeGroupTools()
	}
	m.reveal = nil
	m.nodeQuery, m.searchFolds = "", nil
	if input, ok := m.document.FindByID("node-search"); ok {
		input.SetAttribute("value", "")
	}
	m.setTestStatus("")
	m.delays = nil
	m.nextDelayExpiry = time.Time{}
	m.settings, m.profileIDs = m.store.SelectionSnapshot()
	m.restoreGroupUI(m.settings.UIState)
	m.overviewLevel = ""
}
