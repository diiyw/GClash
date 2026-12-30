package core

import (
	"maps"
	"slices"
	"strings"
)

// ProxyView keeps the same proxy table for the entire picker. Hidden groups are
// still addressable through their parents. GLOBAL has its own mode-specific UI.
type ProxyView struct {
	Mode             Mode
	Groups           []CoreProxy
	Global           CoreProxy
	ConfiguredGlobal bool // The profile supplies its own GLOBAL instead of mihomo's default.
	ByName           map[string]CoreProxy
	match            string
}

// ProxyView preserves the runtime group order and uses the controller's exact
// membership (including provider nodes). Offline, reconstruct it from the store.
func (state State) ProxyView(live map[string]CoreProxy) ProxyView {
	state = state.scopedProfiles()
	nodes := configNodes(state)
	groups := configGroups(state, nodes)
	configuredGlobal := slices.ContainsFunc(groups, func(g Group) bool { return g.Name == GlobalModeGroup })
	groups = append(groups, state.defaultGroup(nodes, groups))
	v := ProxyView{Mode: state.Settings.Mode, ByName: maps.Clone(live), ConfiguredGlobal: configuredGlobal}
	if len(live) == 0 {
		v.match = state.MatchTarget
		v.ByName = make(map[string]CoreProxy, len(groups)+1)
		members := []string{"DIRECT", "REJECT"}
		for _, node := range nodes {
			members = append(members, node.Name)
		}
		for _, g := range groups {
			v.ByName[g.Name] = g.SavedProxy(state.Settings)
			members = append(members, g.Name)
		}
		if _, ok := v.ByName[GlobalModeGroup]; !ok {
			v.ByName[GlobalModeGroup] = Group{Name: GlobalModeGroup, Type: "select", Proxies: members}.SavedProxy(state.Settings)
		}
	}
	for name, p := range v.ByName {
		if p.Name != name {
			p.Name = name
			v.ByName[name] = p
		}
	}
	v.Global = v.ByName[GlobalModeGroup]
	seen := map[string]bool{GlobalModeGroup: true}
	add := func(name string) {
		p, ok := v.ByName[name]
		if ok && !seen[name] && (p.IsGroup() || len(p.All) > 0) {
			seen[name] = true
			v.Groups = append(v.Groups, p)
		}
	}
	for _, g := range groups {
		add(g.Name)
	}
	var extra []string
	for name, p := range v.ByName {
		if !seen[name] && p.IsGroup() {
			extra = append(extra, name)
		}
	}
	slices.Sort(extra)
	for _, name := range extra {
		add(name)
	}
	return v
}

// RuleUsage is the small part of /rules the overview needs between reloads.
type RuleUsage struct {
	Counts map[string]int
	Match  string
}

func CountRuleTargets(rules []CoreRule) RuleUsage {
	usage := RuleUsage{Counts: map[string]int{}}
	for _, r := range rules {
		usage.Counts[r.Proxy]++
		if usage.Match == "" && strings.EqualFold(r.Type, "Match") {
			usage.Match = r.Proxy
		}
	}
	return usage
}

// OverviewEntries returns the root groups and which one to display. A profile
// preference is meaningful only if the active rules still use that group.
func (v ProxyView) OverviewEntries(usage RuleUsage, preferred string) ([]CoreProxy, int) {
	switch v.Mode {
	case ModeDirect:
		return nil, 0
	case ModeGlobal:
		return []CoreProxy{v.Global}, 0
	}
	var entries, fallback []CoreProxy
	add := func(p CoreProxy) {
		if p.Name == "" || p.Hidden || !p.Selectable() {
			return
		}
		if p.Name != GlobalModeGroup {
			fallback = append(fallback, p)
		}
		if usage.Counts[p.Name] > 0 {
			entries = append(entries, p)
		}
	}
	for _, g := range v.Groups {
		add(g)
	}
	add(v.Global)
	target := usage.Match
	if len(entries) == 0 {
		entries = fallback
		target = v.match
	}
	best := 0
	for i, g := range entries {
		if g.Name == preferred {
			return entries, i
		}
		if g.Name == target || (entries[best].Name != target && usage.Counts[g.Name] > usage.Counts[entries[best].Name]) {
			best = i
		}
	}
	return entries, best
}

// Path follows only actual current members. A pin can be unhealthy and a
// load-balancer has no single current child. Never follow stale or cyclic links.
func (v ProxyView) Path(root CoreProxy) []CoreProxy {
	var path []CoreProxy
	seen := make(map[string]bool)
	for g := root; g.Name != "" && g.Selectable() && !seen[g.Name]; g = v.ByName[g.Now] {
		seen[g.Name] = true
		path = append(path, g)
		if g.Now == "" || !slices.Contains(g.All, g.Now) {
			break
		}
	}
	return path
}

// TrayGroups intentionally keeps preselection available in direct mode.
func (v ProxyView) TrayGroups() []CoreProxy {
	groups := v.Groups
	if v.Mode == ModeGlobal {
		groups = []CoreProxy{v.Global}
	}
	out := make([]CoreProxy, 0, len(groups))
	for _, group := range groups {
		if !group.Hidden && len(group.All) > 0 {
			out = append(out, group)
		}
	}
	return out
}
