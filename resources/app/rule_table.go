package app

import (
	"bytes"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gclash/core"
	"github.com/onix-engine/onix/module"
)

// A block on either side of the viewport absorbs small wheel movements.
// Only the block boundaries are cached, since long rules can wrap.
const ruleBlock = 8

type ruleTable struct {
	list    core.RuleList
	matches []int
	count   int
	tops    []float32
	rows    []module.HTMLNode
	first   int
	view    listViewport
	measure bool
}

// Filter by row number so each keystroke reuses both the full list and
// the match buffer. An unfiltered table uses the original order directly.
func (t *ruleTable) filter(query, kind string) {
	terms := bytes.Fields([]byte(strings.ToLower(query)))
	t.matches = t.matches[:0]
	t.count = t.list.Len()
	if len(terms) != 0 || kind != "" {
		// A first keystroke can match almost every row in a large ruleset.
		t.matches = slices.Grow(t.matches, t.count)
		var line []byte
		searchLabel := strings.ContainsAny(query, core.ProxyLabel(core.GroupName))
		for i := range t.list.Len() {
			entry := t.list.At(i)
			if kind != "" && entry.Kind() != kind {
				continue
			}
			if len(terms) != 0 {
				line = appendLower(line[:0], entry.Rule)
				if searchLabel {
					if label := entry.DisplayRule(); label != entry.Rule {
						line = appendLower(append(line, ' '), label)
					}
				}
				line = appendLower(append(line, ' '), entry.Source)
				line = appendLower(append(line, ' '), entry.Origin)
				if !containsTerms(line, terms) {
					continue
				}
			}
			t.matches = append(t.matches, i)
		}
		t.count = len(t.matches)
	}
	t.rows = nil
	n := (t.count+ruleBlock-1)/ruleBlock + 1
	t.tops = slices.Grow(t.tops[:0], n)[:n]
	for i := range t.tops {
		t.tops[i] = float32(min(i*ruleBlock, t.count) * 36)
	}
}

func appendLower(dst []byte, value string) []byte {
	for _, r := range value {
		if r < utf8.RuneSelf {
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			}
			dst = append(dst, byte(r))
		} else {
			dst = utf8.AppendRune(dst, unicode.ToLower(r))
		}
	}
	return dst
}

func containsTerms(line []byte, terms [][]byte) bool {
	for _, term := range terms {
		if !bytes.Contains(line, term) {
			return false
		}
	}
	return true
}

func (t *ruleTable) entry(i int) core.RuleEntry {
	if len(t.matches) > 0 {
		i = t.matches[i]
	}
	return t.list.At(i)
}

func (t *ruleTable) extraIndex(index int) int {
	if index < 0 || index >= t.count {
		return -1
	}
	return t.entry(index).Index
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
	if t.count <= 2*ruleBlock {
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
	first, end := start*ruleBlock, min(t.count, stop*ruleBlock)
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
		row := m.ruleRow(index, t.entry(index))
		if index == m.selectedRule {
			row.SetAttribute("class", "rule-selected")
		}
		list.Append(row)
		t.rows = append(t.rows, row)
	}
	t.measure = true
}
