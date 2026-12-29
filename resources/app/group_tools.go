package app

import (
	"regexp"
	"strconv"
	"strings"

	"gclash/core"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix/module"
)

type nodeFilter struct {
	Query                       string
	MatchCase, WholeWord, Regex bool
}

type groupOptions struct {
	Filter   nodeFilter
	HideType bool
}

type groupTools struct {
	name, label, testURL string
	options              groupOptions
}

var (
	delayFilter = regexp.MustCompile(`(?i)delay([=<>])(\d+|timeout|error)`)
	typeFilter  = regexp.MustCompile(`(?i)type=(.*)`)
)

type memberMatcher func(*core.Node) bool

// Group filters operate on the proxy name. The page-wide search also
// accepts group labels and protocol names.
func (f nodeFilter) compile(view core.ProxyView, global bool) (memberMatcher, error) {
	query := strings.TrimSpace(f.Query)
	if query == "" {
		return nil, nil
	}
	if match := delayFilter.FindStringSubmatch(query); match != nil {
		symbol, arg := match[1], strings.ToLower(match[2])
		value, _ := strconv.Atoi(arg)
		switch arg {
		case "timeout":
			value = 3000
		case "error":
			value = 100000
		}
		return func(n *core.Node) bool {
			delay := n.Delay
			switch delay {
			case 0:
				return false
			case core.DelayTimeout:
				if symbol == "=" && arg == "timeout" {
					return true
				}
				delay = 0
			case core.DelayError:
				delay = 1000000
			}
			switch symbol {
			case "<":
				return delay <= value
			case ">":
				return delay >= value
			case "=":
				if arg == "timeout" {
					return delay >= 3000 && delay < 100000
				}
				if arg == "error" {
					return delay >= 100000
				}
			}
			return delay == value
		}, nil
	}
	if match := typeFilter.FindStringSubmatch(query); match != nil {
		typ := strings.ToLower(match[1])
		return func(n *core.Node) bool {
			protocol := view.ByName[n.Name].Type
			if protocol == "" {
				protocol = n.Type
			}
			return strings.Contains(strings.ToLower(protocol), typ)
		}, nil
	}
	if f.Regex || f.WholeWord {
		pattern := query
		if !f.Regex {
			pattern = `\b` + regexp.QuoteMeta(query) + `\b`
		}
		if !f.MatchCase {
			pattern = "(?i)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
		return func(n *core.Node) bool { return re.MatchString(n.Name) }, nil
	}
	if !f.MatchCase {
		query = strings.ToLower(query)
	}
	return func(n *core.Node) bool {
		text := n.Name
		if global {
			text += " " + n.Type
		}
		if !f.MatchCase {
			text = strings.ToLower(text)
		}
		return strings.Contains(text, query)
	}, nil
}

func (m *Mod) openGroupTools(group nodeGroup) {
	name := group.Proxy.Name
	m.closeNodeMenu()
	m.groupTools = groupTools{name: name, label: group.Label, testURL: m.settings.GroupTestURLs[name], options: m.groupOptions[name]}
	m.setPageStatus("group-tools-title", core.ProxyLabel(group.Label))
	m.setPageStatus("group-tools-status", "")
	m.renderToolFields()
	dialog, _ := m.document.FindByID("group-tools-dialog")
	dialog.SetHidden(false)
}

func (m *Mod) renderToolFields() {
	draft := m.groupTools
	group := m.proxyView.ByName[draft.name]
	settings := m.settings
	settings.GroupTestURLs = nil
	for _, field := range []struct{ id, value, placeholder string }{
		{"group-filter", draft.options.Filter.Query, "搜索名称、type=ss、delay<200"},
		{"group-url", draft.testURL, settings.DelayURL(group)},
	} {
		m.resetInput(field.id+"-slot", field.id, field.placeholder)
		input, _ := m.document.FindByID(field.id)
		input.SetAttribute("value", field.value)
	}
	m.renderFilterOptions()
}

func (m *Mod) renderFilterOptions() {
	f := m.groupTools.options.Filter
	for _, toggle := range []struct {
		id     string
		active bool
	}{{"group-show-type", !m.groupTools.options.HideType}, {"group-case", f.MatchCase}, {"group-word", f.WholeWord}, {"group-regex", f.Regex}} {
		button, _ := m.document.FindByID(toggle.id)
		class := "pill"
		if toggle.active {
			class += " active"
		}
		button.SetAttribute("class", class)
		button.SetAttribute("aria-pressed", strconv.FormatBool(toggle.active))
		setDisabled(button, toggle.id == "group-word" && f.Regex)
	}
}

func (m *Mod) closeGroupTools() {
	dialog, _ := m.document.FindByID("group-tools-dialog")
	dialog.SetHidden(true)
	m.groupTools = groupTools{}
}

func (m *Mod) onGroupToolsClick(id string) {
	draft := &m.groupTools
	switch id {
	case "group-show-type":
		draft.options.HideType = !draft.options.HideType
	case "group-case":
		draft.options.Filter.MatchCase = !draft.options.Filter.MatchCase
	case "group-word":
		draft.options.Filter.WholeWord = !draft.options.Filter.WholeWord
	case "group-regex":
		draft.options.Filter.Regex = !draft.options.Filter.Regex
	case "group-tools-cancel":
		m.closeGroupTools()
		return
	case "group-tools-reset":
		draft.options = groupOptions{}
		draft.testURL = ""
		m.setPageStatus("group-tools-status", "")
		m.renderToolFields()
		return
	case "group-tools-save":
		draft.testURL = strings.TrimSpace(draft.testURL)
		if draft.testURL != "" && !core.ValidTestURL(draft.testURL) {
			m.setPageStatus("group-tools-status", "请填写有效的 HTTP 或 HTTPS 地址，或留空恢复默认地址")
			return
		}
		if _, err := draft.options.Filter.compile(m.proxyView, false); err != nil {
			m.setPageStatus("group-tools-status", "正则表达式无效")
			return
		}
		m.groupOptions[draft.name] = draft.options
		m.expandGroup(draft.label)
		ui := m.uiState()
		if err := m.updateProfile(func(s *core.State) error {
			s.Settings.UIState = ui
			if draft.testURL == "" {
				delete(s.Settings.GroupTestURLs, draft.name)
			} else {
				if s.Settings.GroupTestURLs == nil {
					s.Settings.GroupTestURLs = make(map[string]string)
				}
				s.Settings.GroupTestURLs[draft.name] = draft.testURL
			}
			return nil
		}); err != nil {
			m.setPageStatus("group-tools-status", err.Error())
			return
		}
		m.settings = m.store.SettingsSnapshot()
		m.closeGroupTools()
		m.renderNodeList()
		return
	}
	m.renderFilterOptions()
}

func (m *Mod) filterMembers(group *nodeGroup, global memberMatcher) {
	query := strings.ToLower(strings.TrimSpace(m.nodeQuery))
	if strings.Contains(strings.ToLower(group.Label), query) || strings.Contains(strings.ToLower(core.ProxyLabel(group.Proxy.Name)), query) {
		global = nil
	}
	local, _ := m.groupOptions[group.Proxy.Name].Filter.compile(m.proxyView, false)
	if global == nil && local == nil && !m.hideUnavailable {
		return
	}
	out := group.Nodes[:0]
	for _, node := range group.Nodes {
		if m.hideUnavailable && m.nodeTestValue(node) < 0 || global != nil && !global(node) || local != nil && !local(node) {
			continue
		}
		out = append(out, node)
	}
	group.Nodes = out
}

func (m *Mod) setGroupToolsButton(button module.HTMLNode, group nodeGroup) {
	title := "分组筛选、协议显示和测速地址"
	if filter := m.groupOptions[group.Proxy.Name].Filter; filter.Query != "" {
		title += " · " + filter.Query
		button.SetAttribute("class", "group-action filtered")
	}
	button.SetAttribute("title", emoji.Display(title))
}
