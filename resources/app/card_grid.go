package app

import (
	"math"
	"net/url"
	"strconv"
	"strings"

	"gclash/core"
	"github.com/onix-engine/onix/module"
)

// Small grids fit in a few screens and don't need row virtualization.
const smallGrid = 48

type cardGrid struct {
	grid      module.HTMLNode
	selector  string
	nodes     []*core.Node
	testCells []module.HTMLNode
	active    string
	view      listViewport
	window    cardWindow
	offscreen bool
}

type cardWindow struct {
	first, end    int
	before, after int
}

// Match the responsive columns, card heights and row gaps in app.html.
func (g *cardGrid) windowAt(width float32, overview bool) cardWindow {
	count := len(g.nodes)
	if count == 0 || count <= smallGrid && !g.offscreen {
		return cardWindow{end: count}
	}
	columns, pitch, gap := 4, 70, 8
	switch {
	case overview:
		columns, pitch, gap = 3, 42, 6
		if width <= 650 {
			columns = 1
		} else if width <= 900 {
			columns = 2
		}
	case width <= 500:
		columns = 1
	case width <= 850:
		columns = 2
	case width <= 1050:
		columns = 3
	}
	const block = 4
	rows := (count + columns - 1) / columns
	if g.offscreen {
		// Keep the exact grid height so neither scrollbar moves when the
		// group's cards leave the outer viewport.
		return cardWindow{after: rows*pitch - gap}
	}
	height := g.view.height
	offset := min(g.view.offset, max(0, float32(rows*pitch-gap)-height))
	top := int(offset) / pitch / block * block
	first := max(0, top-block)
	end := min(rows, top+int(math.Ceil(float64(height)/float64(pitch)))+2*block)
	return cardWindow{first * columns, min(count, end*columns), first * pitch, (rows - end) * pitch}
}

func (g *cardGrid) visible(width float32, overview bool) []*core.Node {
	g.window = g.windowAt(width, overview)
	clear(g.testCells)
	g.testCells = g.testCells[:0]
	g.grid.Clear()
	if g.window.before == 0 && g.window.after == 0 {
		g.grid.RemoveAttribute("style")
	} else {
		g.grid.SetAttribute("style", "padding-top:"+strconv.Itoa(g.window.before)+"px;padding-bottom:"+strconv.Itoa(g.window.after)+"px")
	}
	return g.nodes[g.window.first:g.window.end]
}

func (m *Mod) refreshCards(content *module.Content) {
	width := m.viewport.Width
	if m.currentView == "overview" {
		cards := &m.overviewCards
		if len(cards.nodes) <= smallGrid {
			return
		}
		if view, ok := readListViewport(content, "overview-nodes"); ok {
			cards.view = view
		}
		if cards.window != cards.windowAt(width, true) {
			m.renderOverviewCards()
		}
		return
	}
	outer, ok := readListViewport(content, "node-groups")
	if !ok {
		return
	}
	// Bounds are unscrolled. Keep a row of slack for the next wheel event.
	const margin = 70
	top := outer.y + outer.offset
	for id, group := range m.nodeGroups {
		if len(group.nodes) == 0 {
			continue
		}
		view, ok := readListViewport(content, id)
		if !ok {
			continue
		}
		group.offscreen = view.y+view.height <= top-margin || view.y >= top+outer.height+margin
		group.view = view
		if group.window != group.windowAt(width, false) {
			m.renderGroupCards(group)
		}
	}
}

func (m *Mod) renderGroupCards(group *renderedNodeGroup) {
	clear(group.rows)
	group.rows = group.rows[:0]
	for _, node := range group.visible(m.viewport.Width, false) {
		item := m.nodeRow(node, group)
		group.grid.Append(item.root)
		if !strings.HasPrefix(node.ID, "builtin:") {
			group.rows = append(group.rows, nodeRowHandle{root: item.root, id: node.ID})
		}
	}
}

// The overview shows both metrics, while the node list follows the batch test mode.
func (m *Mod) renderNodeMetric(grid *cardGrid, button module.HTMLNode, node *core.Node, download bool) {
	if node.ID == "" || strings.HasPrefix(node.ID, "builtin:") {
		button.RemoveAttribute("id")
		return
	}
	overview := grid == &m.overviewCards
	untested := "-"
	if overview {
		untested = "未测"
	}
	action, metric := "ping", "延迟"
	var text, class string
	if download {
		action, metric = "download", "下载速度"
		text, class = downloadText(node.DownloadRate, untested), "delay"
		if overview {
			text = "↓ " + text
			class += " download"
		}
		if node.DownloadRate < 0 {
			class += " dead"
		}
	} else {
		text, class = delayText(node.Delay, untested), delayClass(node.Delay)
	}
	if m.testing && m.testingDownload == download && m.testNodes[node.Name] == node.ID {
		text = spinnerFrame(m.testSeen)
		class += " testing"
		grid.testCells = append(grid.testCells, button)
	}
	button.SetText(text)
	button.SetAttribute("class", class)
	button.SetAttribute("id", "node-"+action+"-"+url.PathEscape(grid.selector)+"|"+node.ID)
	button.SetAttribute("title", "点击测试此节点的"+metric)
	button.SetAttribute("aria-label", "测试 "+node.Name+" 的"+metric)
	setDisabled(button, m.testing)
}
