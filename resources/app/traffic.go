package app

import (
	"cmp"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	"gclash/core"
)

// renderTrafficSwitch paints the settings switch from the engine state.
func (m *Mod) renderTrafficSwitch() {
	m.renderSwitch("set-record-traffic", m.engine.TrafficEnabled())
}

func ruleForConnection(conn core.ConnectionRecord) (string, string) {
	host := cmp.Or(conn.Host, conn.Destination, conn.Address)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap().WithZone("")
		if addr.Is4() {
			return "IP-CIDR", addr.String() + "/32"
		}
		return "IP-CIDR6", addr.String() + "/128"
	}
	return "DOMAIN", strings.TrimSuffix(host, ".")
}

func (m *Mod) showConnectionDetails(id string) {
	for _, conn := range m.trafficTable.records {
		if conn.ID != id {
			continue
		}
		m.connectionKind, m.connectionValue = ruleForConnection(conn)
		m.hideControl("traffic-add-rule", m.connectionValue == "")
		status := "活动"
		if conn.Closed {
			status = "已结束"
		}
		text := fmt.Sprintf("ID：%s\n状态：%s\n协议：%s\n来源：%s\n目标：%s\n目标 IP：%s\n代理链路：%s\n规则：%s %s\n开始：%s\n上传总量：%s\n下载总量：%s\n上传速率：%s/s\n下载速率：%s/s",
			conn.ID, m.tr(status), conn.Network, conn.Source, conn.Address, cmp.Or(conn.Destination, "—"),
			chainLabel(conn.Chains), conn.Rule, conn.RulePayload, conn.Start.Format("2006-01-02 15:04:05"),
			formatBytes(conn.Upload), formatBytes(conn.Download), formatRate(conn.UploadRate), formatRate(conn.DownloadRate))
		text += fmt.Sprintf("\n进程：%s  (UID %d)\n路径：%s\n入站：%s\nDNS：%s", cmp.Or(conn.Process, "—"), conn.UID, cmp.Or(conn.ProcessPath, "—"), cmp.Or(conn.Inbound, "—"), cmp.Or(conn.DNSMode, "—"))
		if details, ok := m.document.FindByID("traffic-details"); ok {
			details.SetText(text)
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
	cols := columns(m.settings.Desktop)
	for j, id := range [...]string{"host", "chain", "rule", "start"} {
		if node, ok := m.document.FindByID("traffic-head-" + id); ok {
			node.SetText(m.tr(columnNames[cols[j]]))
			node.SetHidden(cols[j] == "off")
		}
	}
	if pause, found := m.document.FindByID("traffic-pause"); found {
		if m.trafficPaused {
			pause.SetText(m.tr("继续刷新"))
		} else {
			pause.SetText(m.tr("暂停刷新"))
		}
	}
	stats, records := m.engine.TrafficInto(m.trafficTable.records)
	set := func(id, value string) {
		if node, ok := m.document.FindByID(id); ok {
			node.SetText(m.tr(value))
		}
	}
	set("traffic-up-rate", formatRate(stats.UploadRate)+"/s")
	set("traffic-down-rate", formatRate(stats.DownloadRate)+"/s")
	set("traffic-up-total", formatBytes(stats.UploadTotal))
	set("traffic-down-total", formatBytes(stats.DownloadTotal))
	set("traffic-count", fmt.Sprintf(m.tr("实时 %d 条 · 历史 %d 条（各最多 500 条）"), len(stats.Active), len(stats.History)))
	switch {
	case !m.engine.TrafficEnabled():
		set("traffic-hint", "网络记录已关闭，可在「设置 → 通用」中开启")
	case len(stats.Active)+len(stats.History) == 0:
		set("traffic-hint", "暂无网络记录，可在「设置 → 通用」中关闭记录")
	default:
		set("traffic-hint", "历史记录保存在内存中，重启后清空")
	}
	m.renderTrafficSwitch()
	for _, entry := range []struct{ id, field, label string }{
		{"traffic-sort-upload", "upload", "上传"},
		{"traffic-sort-download", "download", "下载"},
	} {
		if node, found := m.document.FindByID(entry.id); found {
			entry.label = m.tr(entry.label)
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
	connections := records
	switch m.trafficStatusFilter {
	case "closed":
		connections = records[:copy(records, stats.History)]
	case "active":
		connections = records[:len(stats.Active)]
	}
	query := strings.ToLower(strings.TrimSpace(m.trafficQuery))
	if query != "" {
		filtered := connections[:0]
		for _, conn := range connections {
			haystack := strings.ToLower(conn.Address + " " + conn.Destination + " " + strings.Join(conn.Chains, " ") + " " + conn.Rule + " " + conn.RulePayload + " " + conn.Process + " " + conn.ProcessPath + " " + conn.Network + " " + conn.Source + " " + conn.Inbound)
			if slices.Contains(conn.Chains, core.GroupName) {
				haystack += " " + core.ProxyLabel(core.GroupName)
			}
			if strings.Contains(haystack, query) {
				filtered = append(filtered, conn)
			}
		}
		connections = filtered
	}
	clear(records[len(connections):])
	set("traffic-filter-count", fmt.Sprintf(m.tr("显示 %d 条"), len(connections)))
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
}
