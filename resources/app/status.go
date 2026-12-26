package app

import (
	"strconv"
	"strings"

	"gclash/core"
	"gclash/internal/emoji"
)

// ratePeak sets a common scale for both curves.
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

func (m *Mod) refreshStatus() {
	status := m.engine.Snapshot()
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(emoji.Display(value))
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
	set("total-traffic", "↓ "+formatBytes(status.DownloadTotal)+" · ↑ "+formatBytes(status.UploadTotal))
	dotClass, text := "dot", "未启动"
	switch {
	case m.session.Installing:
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
	m.renderTakeover("sysproxy", status.SystemProxy)
	m.renderTunStatus(status)
	if status.Error != "" {
		set("sysproxy-hint", status.Error)
	} else {
		set("sysproxy-hint", "混合端口 "+strconv.Itoa(status.MixedPort))
	}
	m.renderCoreVersion()
	switch {
	case m.session.Installing:
		set("core-hint", "正在安装 mihomo 内核…")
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
		set("core-hint", "未找到 mihomo，请填写可执行文件路径或下载安装内核")
	}
}
