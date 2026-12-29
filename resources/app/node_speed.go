package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"gclash/core"
	"gclash/internal/emoji"
)

type nodeTestResult struct {
	values map[string]int64
	err    error
}

func (m *Mod) testAllNodes() {
	var nodes []*core.Node
	for _, group := range m.displayedGroups() {
		nodes = append(nodes, group.Nodes...)
	}
	m.startNodeTest(nodes, "全部节点", "", "", m.downloadMode)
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
	if m.discardTest {
		m.discardTest = false
		m.setTestStatus("")
		return
	}
	label := "延迟测试"
	if download {
		label = "下载测速"
	}
	successful := 0
	if len(result.values) > 0 {
		now := time.Now()
		if !download {
			m.cacheDelays(result.values, now)
			m.liveProxies = nil
			m.engine.NotifyProxyChange()
		}
		if err := m.updateProfile(func(state *core.State) error {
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
					node.DelayAt, node.DelayGroup = now, m.testGroupName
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
		label = "停止测速"
		icon = "icons/group-stop.svg"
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

func (m *Mod) testNodeByID(key, id string, download bool) {
	if m.testing || id == "" {
		return
	}
	group, err := url.PathUnescape(key)
	if err != nil {
		return
	}
	var members []*core.Node
	var groupID string
	switch m.currentView {
	case "overview":
		if group != m.overviewCards.proxy.Name || m.settings.Mode == core.ModeDirect {
			return
		}
		members, groupID = m.overviewCards.nodes, groupSlug(group)
	case "nodes":
		if download != m.downloadMode {
			return
		}
		for _, candidate := range m.displayedGroups() {
			if candidate.Proxy.Name == group {
				members, groupID = candidate.Nodes, groupSlug(candidate.Label)
				break
			}
		}
	}
	for _, node := range members {
		if node.ID == id {
			m.startNodeTest([]*core.Node{node}, node.Name, groupID, group, download)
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
	reveal := m.currentView == "nodes" && m.groupCollapsed(group)
	if m.downloadMode != download || reveal {
		if reveal {
			m.expandGroup(group.Label)
		}
		m.downloadMode = download
		m.persistUI()
		m.renderTesting()
	}
	m.startNodeTest(group.Nodes, core.ProxyLabel(group.Label), slug, group.Proxy.Name, download)
}

func (m *Mod) setTestStatus(text string) {
	m.testStatus = text
	m.setPageStatus("node-status", text)
	m.renderOverviewTestStatus()
}

func (m *Mod) renderOverviewTestStatus() {
	if m.currentView != "overview" {
		return
	}
	if status, ok := m.document.FindByID("overview-test-status"); ok {
		status.SetText(emoji.Display(m.testStatus))
		status.SetHidden(m.testStatus == "" || m.testGroupID != groupSlug(m.overviewCards.proxy.Name))
	}
}

func (m *Mod) measuring(group string, node *core.Node, download bool) bool {
	return m.testing && !m.discardTest && m.testingDownload == download &&
		(m.testGroupName == "" || m.testGroupName == group) &&
		node.ID != "" && m.testNodes[measurementKey(node)] == node.ID
}

func measurementKey(node *core.Node) string {
	if node.Provider != "" {
		return node.ID
	}
	return node.Name
}

func (m *Mod) startNodeTest(nodes []*core.Node, label, groupID, groupName string, download bool) {
	if m.testing {
		return
	}
	m.testGroupID, m.testGroupName = groupID, groupName
	if !m.engine.Enabled || !m.engine.ProcessAlive() {
		m.setTestStatus("内核未运行，无法测速")
		return
	}
	targets := make(map[string]string, len(nodes))
	names := make([]string, 0, len(nodes))
	var probes []core.DelayTarget
	for _, node := range nodes {
		key := measurementKey(node)
		if _, found := targets[key]; found || !canMeasure(node, download, m.currentView == "overview") {
			continue
		}
		targets[key] = node.ID
		if !download {
			probes = append(probes, core.DelayTarget{Key: key, Name: node.Name, Provider: node.Provider})
		}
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.testCancel, m.testDone = cancel, done
	if download {
		progress := make(chan [2]int, 1)
		m.testProgress = progress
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
	config := m.proxyView.ByName[groupName]
	go func() {
		defer close(done)
		defer cancel()
		delays := m.engine.ProbeMembers(ctx, config, probes)
		if delays == nil && ctx.Err() == nil {
			m.testResults <- nodeTestResult{err: errors.New("内核没有返回结果")}
			return
		}
		values := make(map[string]int64, len(delays))
		for name, delay := range delays {
			values[name] = int64(delay)
		}
		m.testResults <- nodeTestResult{values: values, err: ctx.Err()}
	}()
}

func (m *Mod) nodeTestValue(node *core.Node) int64 {
	if m.downloadMode {
		return node.DownloadRate
	}
	return int64(node.Delay)
}

func delayText(delay int, untested string) string {
	switch {
	case delay == 0:
		return untested
	case delay == core.DelayError:
		return "错误"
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
	case delay < 250:
		return "delay fast"
	case delay < 400:
		return "delay medium"
	default:
		return "delay slow"
	}
}

func canMeasure(node *core.Node, download, overview bool) bool {
	if download {
		return testableNode(node)
	}
	return node.ID != "" && !unresolvedNode(node) && (!overview || node.Name != "DIRECT" && node.Name != "REJECT")
}

type delayKey struct{ group, id string }
type delayEntry struct {
	delay int
	at    time.Time
}

func (m *Mod) cacheDelays(values map[string]int64, at time.Time) {
	if m.delays == nil {
		m.delays = make(map[delayKey]delayEntry)
	}
	for key, entry := range m.delays {
		if at.Sub(entry.at) > core.DelayTTL {
			delete(m.delays, key)
		}
	}
	for name, value := range values {
		m.delays[delayKey{m.testGroupName, m.testNodes[name]}] = delayEntry{int(value), at}
	}
}

// A node can appear under multiple test URLs. Copy only the display records
// whose result differs between groups, leaving shared node snapshots immutable.
func (m *Mod) applyDelays(group string, nodes []*core.Node) {
	now := time.Now()
	for i, node := range nodes {
		delay := node.Delay
		if node.DelayGroup != "" && node.DelayGroup != group || !node.DelayAt.IsZero() && now.Sub(node.DelayAt) > core.DelayTTL {
			delay = 0
		}
		entry := m.delays[delayKey{group, node.ID}]
		if all := m.delays[delayKey{"", node.ID}]; all.at.After(entry.at) {
			entry = all
		}
		if now.Sub(entry.at) <= core.DelayTTL {
			delay = entry.delay
			m.expireDelayAfter(entry.at)
		} else if history := m.proxyView.ByName[node.Name].History; len(history) > 0 && (delay == 0 || node.DelayAt.IsZero()) {
			delay = history[len(history)-1].Delay
			if delay == 0 || delay > 100000 {
				delay = core.DelayError
			}
		}
		if !node.DelayAt.IsZero() && now.Sub(node.DelayAt) <= core.DelayTTL {
			m.expireDelayAfter(node.DelayAt)
		}
		if delay > 100000 {
			delay = core.DelayError
		} else if m.settings.TestTimeout > 0 && delay >= m.settings.TestTimeout {
			delay = core.DelayTimeout
		}
		if delay != node.Delay {
			copy := *node
			copy.Delay = delay
			nodes[i] = &copy
		}
	}
}

// Repaint at expiry even if a static group's member list never changes.
func (m *Mod) expireDelayAfter(at time.Time) {
	expires := at.Add(core.DelayTTL)
	if m.nextDelayExpiry.IsZero() || expires.Before(m.nextDelayExpiry) {
		m.nextDelayExpiry = expires
	}
}
