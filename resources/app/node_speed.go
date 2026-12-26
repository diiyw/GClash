package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gclash/core"
	"gclash/internal/emoji"
)

type nodeTestResult struct {
	values map[string]int64
	err    error
}

func (m *Mod) testAllNodes() {
	state := m.store.NodeSnapshot()
	var nodes []*core.Node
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

func (m *Mod) testNodeByID(group, id string, download bool) {
	if m.testing || id == "" {
		return
	}
	groupID := ""
	var target *core.Node
	switch m.currentView {
	case "overview":
		if group != url.PathEscape(m.overviewCards.selector) {
			return
		}
		groupID = groupSlug(m.overviewCards.selector)
		for _, node := range m.overviewCards.nodes {
			if node.ID == id {
				target = node
				break
			}
		}
	case "nodes":
		if download != m.downloadMode {
			return
		}
		if node, ok := m.store.NodeByID(id); ok {
			target = &node
		}
	}
	if target != nil {
		m.startNodeTest([]*core.Node{target}, target.Name, groupID, download)
		m.renderOverviewProxy()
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
	m.startNodeTest(group.Nodes, core.ProxyLabel(group.Label), slug, download)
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
		status.SetHidden(m.testStatus == "" || m.testGroupID != groupSlug(m.overviewSelector.Name))
	}
}

func (m *Mod) startNodeTest(nodes []*core.Node, label, groupID string, download bool) {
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
