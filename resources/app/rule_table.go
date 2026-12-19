package app

import (
	"sort"
	"strconv"

	"gclash/core"
	"github.com/onix-engine/onix/module"
)

// A block on either side of the viewport absorbs small wheel movements.
// Only the block boundaries are cached, since long rules can wrap.
const ruleBlock = 8

type ruleTable struct {
	entries []core.RuleEntry
	tops    []float32
	rows    []module.HTMLNode
	first   int
	view    listViewport
	measure bool
}

func (t *ruleTable) reset(entries []core.RuleEntry) {
	t.entries = entries
	t.rows = nil
	t.tops = make([]float32, (len(entries)+ruleBlock-1)/ruleBlock+1)
	for i := range t.tops {
		t.tops[i] = float32(min(i*ruleBlock, len(entries)) * 36)
	}
}

func (t *ruleTable) extraIndex(index int) int {
	if index < 0 || index >= len(t.entries) || t.entries[index].Origin != core.RuleOriginExtra {
		return -1
	}
	return t.entries[index].Index
}

// Replace the estimated heights of newly laid out blocks with their actual
// heights. The first unseen block and all later boundaries move together.
func (t *ruleTable) measureRows() {
	var delta float32
	block := t.first / ruleBlock
	for i := 0; i < len(t.rows); i += ruleBlock {
		first, ok := t.rows[i].Bounds()
		last, found := t.rows[min(i+ruleBlock, len(t.rows))-1].Bounds()
		if !ok || !found {
			return
		}
		bottom := t.tops[block] + (last.Y - first.Y) + last.Height
		block++
		delta = bottom - t.tops[block]
		t.tops[block] = bottom
	}
	if delta != 0 {
		for i := block + 1; i < len(t.tops); i++ {
			t.tops[i] += delta
		}
	}
	t.measure = false
}

func (m *Mod) refreshRuleRows(content *module.Content) {
	t := &m.rules
	if len(t.entries) <= 2*ruleBlock {
		return
	}
	view, ok := readListViewport(content, "rule-scroll")
	if !ok || (!t.measure && view == t.view) {
		return
	}
	if t.measure || view.width != t.view.width {
		t.measureRows()
	}
	t.view = view
	m.renderRuleRows()
}

func (m *Mod) renderRuleRows() {
	t := &m.rules
	blocks := len(t.tops) - 1
	total := t.tops[blocks]
	offset := min(t.view.offset, max(0, total-t.view.height))
	start := max(0, sort.Search(blocks, func(i int) bool { return t.tops[i+1] > offset })-1)
	stop := min(blocks, sort.Search(blocks, func(i int) bool { return t.tops[i+1] >= offset+t.view.height })+2)
	first, end := start*ruleBlock, min(len(t.entries), stop*ruleBlock)
	if t.rows != nil && first == t.first && end-first == len(t.rows) {
		return
	}
	before, _ := m.document.FindByID("rule-before")
	after, _ := m.document.FindByID("rule-after")
	before.SetAttribute("style", "height:"+strconv.FormatFloat(float64(t.tops[start]), 'f', -1, 32)+"px")
	after.SetAttribute("style", "height:"+strconv.FormatFloat(float64(total-t.tops[stop]), 'f', -1, 32)+"px")
	list := m.lists["rule-list"]
	list.Clear()
	t.first = first
	t.rows = make([]module.HTMLNode, 0, end-first)
	for index := first; index < end; index++ {
		row := m.ruleRow(index, t.entries[index])
		if index == m.selectedRule {
			row.SetAttribute("class", "rule-selected")
		}
		list.Append(row)
		t.rows = append(t.rows, row)
	}
	t.measure = true
}
