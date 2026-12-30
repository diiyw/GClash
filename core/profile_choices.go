package core

import (
	"maps"
	"slices"
	"strings"
)

// GClash can merge multiple subscriptions. Their ordered IDs identify the
// active profile because order determines group aliases and the first effective MATCH.
// The active choices stay in Settings for compatibility with existing stores.
type profileChoices struct {
	IDs      []string          `json:"ids"`
	Groups   map[string]string `json:"groups,omitempty"`
	TestURLs map[string]string `json:"testUrls,omitempty"`
	Selected string            `json:"selected,omitempty"`
	GroupUI  map[string]string `json:"groupUI,omitempty"`
}

// ActiveProfiles identifies the documents that supply the current routes.
// A new URL stays eligible for refresh but does not replace the selection
// until its first download succeeds. Older backups may lack a node count.
func (state *State) ActiveProfiles() []string {
	ids := make([]string, 0, len(state.Subscriptions))
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		if sub.URL != "" && sub.UpdatedAt.IsZero() && sub.NodeCount == 0 && len(sub.Groups) == 0 &&
			len(sub.ProxyProviders) == 0 && len(sub.Rules) == 0 && !slices.ContainsFunc(state.Nodes, func(n Node) bool { return n.SubID == sub.ID }) {
			continue
		}
		ids = append(ids, sub.ID)
	}
	return ids
}

func (s *Store) ActiveProfiles() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.ActiveProfiles()
}

// SelectionSnapshot pairs the displayed preferences and their owner even
// when a background refresh publishes a new profile at the same time.
func (s *Store) SelectionSnapshot() (Settings, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Settings.clone(), s.state.ActiveProfiles()
}

// Theme, overview sort and other window preferences are shared. Group
// tools and the overview root belong to the profile that supplied the names.
func profileUIKey(key string) bool {
	return key == "overviewGroup" || key == "nodeScroll" || key == "nodeSort" || strings.HasPrefix(key, "collapse.") ||
		strings.HasPrefix(key, "nodeSort.") || strings.HasPrefix(key, "nodeOptions.")
}

// Change the preference set in the same store transaction as the subscriptions.
func (state *State) switchProfile(previous []string) {
	current := state.ActiveProfiles()
	if slices.Equal(previous, current) {
		return
	}
	s := &state.Settings
	old := profileChoices{IDs: previous, Groups: s.GroupSelections, TestURLs: s.GroupTestURLs, Selected: s.Selected, GroupUI: make(map[string]string)}
	for key, value := range s.UIState {
		if profileUIKey(key) {
			if value != "" || strings.HasPrefix(key, "nodeSort.") {
				old.GroupUI[key] = value
			}
			delete(s.UIState, key)
		}
	}
	next := profileChoices{}
	for i, choices := range state.InactiveProfiles {
		if slices.Equal(choices.IDs, current) {
			next = choices
			state.InactiveProfiles = slices.Delete(state.InactiveProfiles, i, i+1)
			break
		}
	}
	if len(old.Groups) > 0 || len(old.TestURLs) > 0 || old.Selected != GroupName || len(old.GroupUI) > 0 {
		state.InactiveProfiles = append(state.InactiveProfiles, old)
	}
	s.GroupSelections = next.Groups
	s.GroupTestURLs = next.TestURLs
	s.Selected = next.Selected
	if len(next.GroupUI) > 0 {
		if s.UIState == nil {
			s.UIState = make(map[string]string)
		}
		for key, value := range next.GroupUI {
			if profileUIKey(key) {
				s.UIState[key] = value
			}
		}
	}
}

// Use the provider's stable name to match a node across downloads. In
// particular "A" in a newly added profile must not steal another profile's A.
func providerName(node Node) string {
	if node.Original != "" {
		return node.Original
	}
	return node.Name
}

func renameMembers(groups []Group, changes map[string]string) {
	for i := range groups {
		for j, name := range groups[i].Proxies {
			if replacement, ok := changes[name]; ok {
				groups[i].Proxies[j] = replacement
			}
		}
	}
}

func (state *State) renameChoices(id string, changes map[string]string) {
	if len(changes) == 0 {
		return
	}
	update := func(selected *string, groups map[string]string) {
		if replacement, ok := changes[*selected]; ok {
			*selected = replacement
		}
		for group, name := range groups {
			if replacement, ok := changes[name]; ok {
				groups[group] = replacement
			}
		}
	}
	if slices.Contains(state.ActiveProfiles(), id) {
		update(&state.Settings.Selected, state.Settings.GroupSelections)
	}
	for i := range state.InactiveProfiles {
		p := &state.InactiveProfiles[i]
		if slices.Contains(p.IDs, id) {
			update(&p.Selected, p.Groups)
		}
	}
	renameMembers(state.Groups, changes)
}

func cloneGroups(groups []Group) []Group {
	out := slices.Clone(groups)
	for i := range out {
		out[i].Proxies = slices.Clone(out[i].Proxies)
		out[i].Config = maps.Clone(out[i].Config)
	}
	return out
}
