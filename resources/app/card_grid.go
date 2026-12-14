package app

import (
	"math"
	"strconv"
	"strings"

	"gclash/core"
	"github.com/onix-engine/onix/module"
)

// Small grids fit in a few screens and don't need row virtualization.
const smallGrid = 48

type cardGrid struct {
	grid      displayNode
	nodes     []core.Node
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

func (g *cardGrid) visible(width float32, overview bool) []core.Node {
	g.window = g.windowAt(width, overview)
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
	clear(group.testCells)
	group.testCells = group.testCells[:0]
	for _, node := range group.visible(m.viewport.Width, false) {
		item := m.nodeRow(node, group.selector, group.active)
		group.grid.Append(item.root)
		if id, testing := m.testNodes[node.Name]; m.testing && testing && id == node.ID {
			item.delay.SetText(spinnerFrame(m.testSeen))
			item.delay.SetAttribute("class", "delay testing")
			group.testCells = append(group.testCells, item.delay)
		}
		if !strings.HasPrefix(node.ID, "builtin:") {
			group.rows = append(group.rows, nodeRowHandle{root: item.root, id: node.ID})
		}
	}
}
