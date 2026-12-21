package app

import (
	"math"
	"strconv"
	"strings"
	"time"

	"gclash/core"
	"gclash/internal/emoji"
	"github.com/onix-engine/onix/module"
)

// The table's fixed line height and action buttons give each data row a
// 33px border box. The spacers keep the native scrollbar sized for all rows.
const trafficRowHeight = 33

type trafficTable struct {
	records []core.ConnectionRecord
	rows    []*trafficRow
	first   int
	listViewport
	rowsFit bool
}

type trafficRow struct {
	id    string
	root  module.HTMLNode
	state module.HTMLNode
	close module.HTMLNode
	cells [6]module.HTMLNode
}

func (m *Mod) refreshTraffic(content *module.Content) {
	if m.currentView != "traffic" {
		return
	}
	table := &m.trafficTable
	if view, ok := readListViewport(content, "traffic-scroll"); ok {
		table.listViewport = view
	}
	if !m.trafficPaused && time.Since(m.trafficTick) >= 900*time.Millisecond {
		m.renderTraffic()
	} else {
		m.renderTrafficRows(false)
	}
}

func (m *Mod) renderTrafficRows(dataChanged bool) {
	table := &m.trafficTable
	count := len(table.records)
	// Match the header's gutter when the native scrollbar is absent.
	rowsFit := count > 0 && float32(count*trafficRowHeight) <= table.height
	if rowsFit != table.rowsFit {
		pane, _ := m.document.FindByID("traffic-scroll")
		pane.SetAttribute("data-rows-fit", strconv.FormatBool(rowsFit))
		table.rowsFit = rowsFit
	}
	// Render in small blocks so a wheel gesture can move several rows before
	// either end of the mounted window needs to change.
	const block = 6
	offset := min(table.offset, max(0, float32(count*trafficRowHeight)-table.height))
	top := int(offset) / trafficRowHeight / block * block
	first := max(0, top-block)
	visible := int(math.Ceil(float64(table.height) / trafficRowHeight))
	end := min(count, top+visible+2*block)
	if !dataChanged && first == table.first && end-first == len(table.rows) {
		return
	}
	table.first = first
	for _, spacer := range []struct {
		id   string
		rows int
	}{{"traffic-before", first}, {"traffic-after", count - end}} {
		node, _ := m.document.FindByID(spacer.id)
		node.SetAttribute("style", "height:"+strconv.Itoa(spacer.rows*trafficRowHeight)+"px")
	}
	visibleRecords := table.records[first:end]
	// Keep controls attached across rate updates, including the one under
	// the pointer. Only reconcile the DOM order when membership/order changes.
	sameOrder := len(table.rows) == len(visibleRecords)
	if sameOrder {
		for i, record := range visibleRecords {
			if table.rows[i].id != record.ID {
				sameOrder = false
				break
			}
		}
	}
	if !sameOrder {
		existing := make(map[string]*trafficRow, len(table.rows))
		for _, row := range table.rows {
			existing[row.id] = row
		}
		list := m.lists["traffic-list"]
		list.Clear()
		table.rows = nil
		for _, record := range visibleRecords {
			row := existing[record.ID]
			if row == nil {
				row = m.newTrafficRow(record.ID)
			} else {
				delete(existing, record.ID)
			}
			list.Append(row.root)
			table.rows = append(table.rows, row)
		}
	}
	for i, record := range visibleRecords {
		table.rows[i].update(record)
	}
}

func (m *Mod) newTrafficRow(id string) *trafficRow {
	row := &trafficRow{id: id, root: m.templates["traffic-row-template"].Clone()}
	row.state, _ = row.root.FindByID("traffic-state")
	releaseIDs(row.root, row.state)
	for i, column := range [...]string{"host", "chain", "rule", "upload", "download", "start"} {
		row.cells[i], _ = row.root.FindByID("traffic-" + column)
		row.cells[i].RemoveAttribute("id")
	}
	info, _ := row.root.FindByID("traffic-info")
	info.SetAttribute("id", "traffic-info-"+id)
	row.close, _ = row.root.FindByID("traffic-close")
	row.close.SetAttribute("id", "traffic-close-"+id)
	return row
}

func chainLabel(chain []string) string {
	var label strings.Builder
	for i, name := range chain {
		if i > 0 {
			label.WriteString(" → ")
		}
		label.WriteString(core.ProxyLabel(name))
	}
	return label.String()
}

func (row *trafficRow) update(conn core.ConnectionRecord) {
	if conn.Closed {
		row.root.SetAttribute("class", "closed")
		row.state.SetText("已结束")
		row.state.SetAttribute("title", "结束于 "+conn.End.Format("15:04:05"))
	} else {
		row.root.RemoveAttribute("class")
		row.state.SetText("活动")
		row.state.RemoveAttribute("title")
	}
	row.close.SetHidden(conn.Closed)
	for i, text := range [...]string{
		conn.Address, chainLabel(conn.Chains), conn.Rule,
		formatRate(conn.UploadRate) + "/s", formatRate(conn.DownloadRate) + "/s", conn.Start.Format("15:04:05"),
	} {
		row.cells[i].SetText(emoji.Display(text))
		row.cells[i].SetAttribute("title", text)
	}
}
