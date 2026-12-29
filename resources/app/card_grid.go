package app

import (
	"math"
	"net/url"
	"slices"
	"strconv"

	"gclash/core"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene"
)

// Small grids fit in a few screens and don't need row virtualization.
const smallGrid = 48

type cardGrid struct {
	grid      module.HTMLNode
	proxy     core.CoreProxy
	nodes     []*core.Node
	testCells []module.HTMLNode
	view      listViewport
	window    cardWindow
	offscreen bool
}

type cardWindow struct {
	first, end    int
	before, after int
}

type groupReveal struct {
	label, memberOf string
	laidOut         bool
}

// The node page has an outer list and a scrollable pane per expanded group.
// Keep offsets in memory while scrolling and flush with the other preferences
// on navigation or close. A search must never replace the normal positions.
type nodeScrollState struct {
	saved         map[core.Mode]map[string]float32
	mode          core.Mode
	restore       int
	search, dirty bool
}

func (s *nodeScrollState) remember(group string, offset float32) {
	if s.restore != 0 || s.search || s.saved[s.mode][group] == offset {
		return
	}
	if s.saved == nil {
		s.saved = make(map[core.Mode]map[string]float32)
	}
	if s.saved[s.mode] == nil {
		s.saved[s.mode] = make(map[string]float32)
	}
	if offset > 0 {
		s.saved[s.mode][group] = offset
	} else {
		delete(s.saved[s.mode], group)
		if len(s.saved[s.mode]) == 0 {
			delete(s.saved, s.mode)
		}
	}
	s.dirty = true
}

// Match the responsive columns, card heights and row gaps in app.html.
func cardLayout(width float32, overview bool) (columns, pitch, gap int) {
	columns, pitch, gap = 4, 70, 8
	switch {
	case overview:
		columns, pitch, gap = 3, 54, 8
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
	return
}

func (g *cardGrid) windowAt(width float32, overview bool) cardWindow {
	count := len(g.nodes)
	if count == 0 || count <= smallGrid && !g.offscreen {
		return cardWindow{end: count}
	}
	columns, pitch, gap := cardLayout(width, overview)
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

// HTML panes use UIScroll directly, without a native ScrollArea component.
// Clamp to the laid-out content and stop any pending wheel momentum.
func scrollCards(content *module.Content, id string, y float32) float32 {
	pane, ok := content.HTMLNode(content.Root(), id)
	if !ok {
		return 0
	}
	area, ok := pane.ScrollContainer()
	if !ok {
		return 0
	}
	scroll := content.Mut[scene.UIScroll](area)
	if scroll == nil {
		return 0
	}
	y = max(0, min(y, scroll.ContentSize.Y()-scroll.ViewportSize.Y()))
	scroll.Position[1], scroll.Momentum[1] = -y, 0
	return y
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
	scroll := &m.nodeScroll
	// Advance even when the outer list is still hidden on its first frame.
	// Waiting an extra frame would undo the user's first wheel event.
	if scroll.restore == 2 {
		scroll.restore--
		return
	}
	outer, ok := readListViewport(content, "node-groups")
	if !ok {
		return
	}
	restore := scroll.restore == 1
	scroll.restore = 0
	var saved map[string]float32
	if restore {
		if !scroll.search {
			saved = scroll.saved[scroll.mode]
		}
		outer.offset = scrollCards(content, "node-groups", saved[""])
	}
	locate := ""
	if pending := m.reveal; pending != nil && !pending.laidOut {
		// Newly expanded groups get a scroll range on the next layout.
		pending.laidOut = true
	} else if pending != nil {
		m.reveal = nil
		locate = pending.memberOf
		if head, found := m.document.FindByID("group-head-" + groupSlug(pending.label)); found {
			if bounds, ok := head.Bounds(); ok && bounds.Height > 0 {
				outer.offset = scrollCards(content, "node-groups", bounds.Y-outer.y)
			}
		}
	}
	scroll.remember("", outer.offset)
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
		if restore {
			view.offset = scrollCards(content, id, saved[group.proxy.Name])
		}
		if locate == group.proxy.Name {
			index := slices.IndexFunc(group.nodes, func(node *core.Node) bool { return node.Name == group.proxy.Now })
			if index >= 0 {
				columns, pitch, gap := cardLayout(width, false)
				center := float32(index/columns*pitch) + float32(pitch-gap)/2
				view.offset = scrollCards(content, id, center-view.height/2)
			}
		}
		scroll.remember(group.proxy.Name, view.offset)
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
		if testableNode(node) {
			group.rows = append(group.rows, nodeRowHandle{root: item.root, id: node.ID})
		}
	}
}

// The overview shows both metrics, while the node list follows the batch test mode.
func (m *Mod) renderNodeMetric(grid *cardGrid, button module.HTMLNode, node *core.Node, download bool) {
	if !canMeasure(node, download, grid == &m.overviewCards) {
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
	if m.measuring(grid.proxy.Name, node, download) {
		text = spinnerFrame(m.testSeen)
		class += " testing"
		grid.testCells = append(grid.testCells, button)
	}
	button.SetText(text)
	button.SetAttribute("class", class)
	button.SetAttribute("id", "node-"+action+"-"+url.PathEscape(grid.proxy.Name)+"|"+node.ID)
	button.SetAttribute("title", "点击测试此节点的"+metric)
	button.SetAttribute("aria-label", "测试 "+node.Name+" 的"+metric)
	setDisabled(button, m.testing)
}

// The checkmark always tracks the current outbound. A pin can be on a
// different card while the preferred member fails its health check.
func renderChoice(card, button module.HTMLNode, group core.CoreProxy, node *core.Node, class string) {
	name := node.Name
	label := core.ProxyLabel(name)
	hint := "点击将 " + core.ProxyLabel(group.Name) + " 切换到 " + label
	if unresolvedNode(node) {
		button.SetAttribute("disabled", "")
		hint = "节点来源尚未加载或无法确定"
	} else if group.Selectable() {
		class += " clickable"
	} else {
		button.SetAttribute("disabled", "")
		hint = "此分组由内核选择出口"
	}
	selected := !unresolvedNode(node) && name == group.Now
	if selected {
		class += " active"
	}
	if group.Automatic() && !unresolvedNode(node) {
		hint = "点击固定 " + label
		if group.Fixed == name {
			class += " pinned"
			hint = "点击取消固定 " + label
		}
		label = hint
	}
	card.SetAttribute("class", class)
	button.SetAttribute("title", hint)
	button.SetAttribute("aria-label", label)
	button.SetAttribute("aria-pressed", strconv.FormatBool(selected))
}
