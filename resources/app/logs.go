package app

import (
	"fmt"
	"strconv"
	"strings"

	"gclash/internal/emoji"
)

// updateLogCounters writes the totals of each source.
func (m *Mod) updateLogCounters(shown, coreLines, guiLines int) {
	node, ok := m.document.FindByID("log-count")
	if !ok {
		return
	}
	node.SetText(fmt.Sprintf(m.tr("%d 条日志 · 内核 %d · GUI %d"), shown, coreLines, guiLines))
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
			pause.SetText(m.tr("继续刷新"))
		} else {
			pause.SetText(m.tr("暂停刷新"))
		}
	}
	list, ok := m.document.FindByID("log-list")
	if !ok {
		return
	}
	logs := m.engine.Logs()
	coreLines, guiLines, revision := logs.Stats()
	m.logSeen = revision
	if filter, ok := m.document.FindByID("log-level-filter"); ok {
		for i, value := range []string{"", "debug", "info", "warning", "error"} {
			if value == m.logLevelFilter {
				filter.SetSelectedIndex(i)
				break
			}
		}
	}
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
		node.SetAttribute("aria-pressed", strconv.FormatBool(entry.value == m.logSource))
	}
	list.SetText(m.logText.Format(entries))
	if len(entries) == 0 {
		if node, ok := m.document.FindByID("log-hint"); ok {
			node.SetText(m.tr("暂无日志：内核日志来自 RESTful /logs 事件流"))
		}
		return
	}
	if node, ok := m.document.FindByID("log-hint"); ok {
		switch m.logSource {
		case "core":
			node.SetText(m.tr("内核日志：RESTful /logs 事件流，同时写入 mihomo.log"))
		case "gui":
			node.SetText(emoji.Display("GUI 日志：" + m.engine.Logs().Path()))
		default:
			node.SetText(m.tr("内核日志来自 RESTful /logs 事件流"))
		}
	}
	if node, ok := m.document.FindByID("log-path"); ok {
		node.SetText(emoji.Display(m.engine.Logs().Path()))
	}
}
