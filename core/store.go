// Package core holds GClash's persistent application data: settings, proxy
// subscriptions and the node list. Everything lives in one JSON file under the
// user configuration directory so the GUI and the mihomo core always agree.
package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Mode is the tunnel mode exposed in the UI.
type Mode string

const (
	ModeRule   Mode = "rule"
	ModeGlobal Mode = "global"
	ModeDirect Mode = "direct"
)

// Node is one proxy entry. Config carries the mihomo proxy mapping without the
// name, which the store keeps unique and stable.
type Node struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"-"` // Runtime-only provider identity for picker members.
	// Original is the provider name, which survives a user rename and keys the
	// subscription's Renames map.
	Original     string         `json:"original,omitempty"`
	Type         string         `json:"type"`
	Server       string         `json:"server"`
	Port         int            `json:"port"`
	Config       map[string]any `json:"config,omitempty"`
	SubID        string         `json:"subId,omitempty"`
	Delay        int            `json:"delay"`
	DelayGroup   string         `json:"delayGroup,omitempty"`
	DelayAt      time.Time      `json:"delayAt,omitzero"`
	DownloadRate int64          `json:"downloadRate,omitempty"`
	Created      time.Time      `json:"created"`
}

// renameNode returns the user label for a provider node name.
func (s *Subscription) renameNode(name string) string {
	if s.Renames == nil {
		return name
	}
	if label, ok := s.Renames[name]; ok && label != "" {
		return label
	}
	return name
}

// SetNodeRename records a custom label for one provider node.
func (s *Store) SetNodeRename(subID, original, label string) error {
	return s.Update(func(state *State) error {
		for index := range state.Subscriptions {
			if state.Subscriptions[index].ID != subID {
				continue
			}
			sub := &state.Subscriptions[index]
			if sub.Renames == nil {
				sub.Renames = map[string]string{}
			}
			label = strings.TrimSpace(label)
			if label == "" || label == original {
				delete(sub.Renames, original)
				// Clearing the label means "go back to the provider name".
				label = original
			} else {
				sub.Renames[original] = label
			}
			// Rename the stored node right away so the UI updates without a
			// round trip to the provider.
			taken := make(map[string]bool, len(state.Nodes))
			for _, node := range state.Nodes {
				if node.SubID != subID || providerName(node) != original {
					taken[node.Name] = true
				}
			}
			for node := range state.Nodes {
				if state.Nodes[node].SubID != subID || providerName(state.Nodes[node]) != original {
					continue
				}
				old := state.Nodes[node].Name
				state.Nodes[node].Original = original
				state.Nodes[node].Name = uniqueName(taken, label, state.Nodes[node].Type)
				changes := map[string]string{old: state.Nodes[node].Name}
				renameMembers(sub.Groups, changes)
				state.renameChoices(subID, changes)
			}
			return nil
		}
		return fmt.Errorf("gclash: subscription %s does not exist", subID)
	})
}

// SubscriptionName derives a readable label from a subscription URL, so an
// unnamed subscription never leaks "https://..." into node names. A URL that
// ends in a file name uses it — proxy.example.com/sub/abc.yaml becomes
// "abc.yaml" — and anything else falls back to the host, because "/sub" is a
// route rather than a file.
func SubscriptionName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "订阅"
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return trimmed
	}
	if name := documentFileName(parsed.Path); name != "" {
		return name
	}
	return parsed.Host
}

// documentFileName returns the last segment of a URL path when it looks like a
// downloaded document, i.e. it carries an extension.
func documentFileName(encoded string) string {
	path, err := url.PathUnescape(strings.TrimSpace(encoded))
	if err != nil {
		path = encoded
	}
	path = strings.TrimSuffix(path, "/")
	if index := strings.LastIndex(path, "/"); index >= 0 {
		path = path[index+1:]
	}
	if path == "" || filepath.Ext(path) == "" {
		return ""
	}
	return path
}

// urlHost returns the host of a subscription URL, or "" when it has none.
func urlHost(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return parsed.Host
}

// Subscription owns either a remote document or an imported local YAML snapshot.
type Subscription struct {
	Overrides      Overrides           `json:"overrides,omitzero"`
	LocalYAML      string              `json:"localYaml,omitempty"`
	Description    string              `json:"description,omitempty"`
	UserAgent      string              `json:"userAgent,omitempty"`
	Timeout        int                 `json:"timeout,omitempty"`
	DownloadMode   string              `json:"downloadMode,omitempty"`
	FollowInterval bool                `json:"followInterval,omitempty"`
	ServerInterval int                 `json:"serverInterval,omitempty"`
	HomePage       string              `json:"homePage,omitempty"`
	Options        map[string]any      `json:"options,omitempty"`
	SubRules       map[string][]string `json:"subRules,omitempty"`
	// Rules holds the rules the subscription document itself shipped; they are
	// applied before the local-network fallback of the generated config.
	Rules           []string                `json:"rules,omitempty"`
	ProxyProviders  proxyProviders          `json:"proxyProviders,omitempty"`
	RuleProviders   map[string]ruleProvider `json:"ruleProviders,omitempty"`
	ID              string                  `json:"id"`
	Name            string                  `json:"name"`
	URL             string                  `json:"url"`
	Enabled         bool                    `json:"enabled"`
	Interval        int                     `json:"interval"` // Legacy and whole-hour intervals.
	IntervalMinutes int                     `json:"intervalMinutes,omitempty"`
	UpdatedAt       time.Time               `json:"updatedAt"`
	LastError       string                  `json:"lastError,omitempty"`
	NodeCount       int                     `json:"nodeCount"`
	// Upload, Download, TrafficTotal and ExpireAt come from the server's
	// Subscription-Userinfo header: the quota the plan offers and when it ends.
	Upload       int64     `json:"upload,omitempty"`
	Download     int64     `json:"download,omitempty"`
	TrafficTotal int64     `json:"trafficTotal,omitempty"`
	ExpireAt     time.Time `json:"expireAt,omitempty"`
	UseProxy     bool      `json:"useProxy"`
	FilterRegex  string    `json:"filterRegex,omitempty"`
	// FileName is the name of the document the last download produced, taken
	// from Content-Disposition or the URL. The label follows it while the user
	// has not picked a name of their own.
	FileName string `json:"fileName,omitempty"`
	// Groups holds the proxy-groups the subscription shipped, so nodes that use
	// dialer-proxy can point at them.
	Groups []Group `json:"groups,omitempty"`
	// Renames maps a provider node name to the label the user prefers. It is
	// applied on every refresh, so a renamed node keeps its label.
	Renames map[string]string `json:"renames,omitempty"`
}

// Group is one proxy-group from a subscription. Proxies keeps the member order
// and may reference other groups or built-ins such as DIRECT.
type Group struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Proxies  []string `json:"proxies,omitempty"`
	URL      string   `json:"url,omitempty"`
	Interval int      `json:"interval,omitempty"`
	// Config carries the remaining options (icon, url-test params, filters).
	Config map[string]any `json:"config,omitempty"`
}

// SavedProxy provides the offline picker state. A pin says nothing about
// which member would pass the next health check.
func (g Group) SavedProxy(settings Settings) CoreProxy {
	proxy := CoreProxy{Name: g.Name, Type: g.Type, All: g.Proxies, TestURL: g.URL, Hidden: g.Config["hidden"] == true}
	switch {
	case g.Name == GroupName:
		proxy.Now = settings.Selected
	case proxy.Automatic():
		proxy.Fixed = settings.GroupSelections[g.Name]
	case proxy.Selectable():
		proxy.Now = settings.GroupSelections[g.Name]
	}
	if proxy.Selectable() && !proxy.Automatic() && len(proxy.All) > 0 && !slices.Contains(proxy.All, proxy.Now) {
		proxy.Now = proxy.All[0]
	}
	return proxy
}

// RuleSubscription is a public Clash/mihomo rule source. Rules keeps the last
// successfully downloaded document so a later network failure never wipes it.
type RuleSubscription struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Enabled   bool      `json:"enabled"`
	Interval  int       `json:"interval"` // hours; 0 disables automatic updates
	UpdatedAt time.Time `json:"updatedAt"`
	LastError string    `json:"lastError,omitempty"`
	Rules     []string  `json:"rules,omitempty"`
	// Format "mrs" marks a single remote .mrs document that the core itself
	// downloads and updates through its rule-provider API.
	Format string `json:"format,omitempty"`
}

// Settings are the user-visible switches of the core.
type Settings struct {
	Chain                 ProxyChain     `json:"chain,omitzero"`
	Network               NetworkOptions `json:"network,omitzero"`
	Desktop               DesktopOptions `json:"desktop,omitzero"`
	Overrides             Overrides      `json:"overrides,omitzero"`
	Mode                  Mode           `json:"mode"`
	SystemProxy           bool           `json:"systemProxy"`
	Tun                   bool           `json:"tun"`
	MixedPort             int            `json:"mixedPort"`
	Controller            string         `json:"controller"`
	Secret                string         `json:"secret"`
	AllowLan              bool           `json:"allowLan"`
	IPv6                  bool           `json:"ipv6"`
	UnifiedDelay          bool           `json:"unifiedDelay"`
	SystemProxyBypass     string         `json:"systemProxyBypass,omitempty"` // Legacy additional entries.
	SystemProxyBypassList []string       `json:"systemProxyBypassList,omitzero"`
	TunStack              string         `json:"tunStack,omitempty"`
	TunOptions            *TunOptions    `json:"tunOptions,omitempty"`

	LogLevel         string            `json:"logLevel"`
	TestURL          string            `json:"testUrl"`
	TestTimeout      int               `json:"testTimeout"`
	GroupTestURLs    map[string]string `json:"groupTestUrls,omitempty"`
	AutoDelay        bool              `json:"autoDelay,omitempty"`
	AutoDelayMinutes int               `json:"autoDelayMinutes,omitempty"`
	Selected         string            `json:"selected"`
	// DisableAutoFollow opts out of switching an unused group's parent.
	DisableAutoFollow bool `json:"disableAutoFollow,omitempty"`
	DisableAutoClose  bool `json:"disableAutoClose,omitempty"`
	// TunGroup is read only to migrate the old TUN-specific choice.
	TunGroup string `json:"tunGroup,omitempty"`
	// GroupSelections remembers each proxy-group's own choice. Selected is kept
	// as the GCLASH/default-selector choice for compatibility with old configs.
	GroupSelections map[string]string `json:"groupSelections,omitempty"`
	RuleSet         []string          `json:"ruleSet,omitempty"`
	// ExtraRules are rules the user added by hand in the rules page. They run
	// before public sources and subscription rules.
	ExtraRules []string `json:"extraRules,omitempty"`
	// CoreBinary pins the mihomo executable. Empty means "look next to the
	// app data directory, then $PATH".
	CoreBinary string `json:"coreBinary,omitempty"`
	// RecordTraffic keeps the network page recording connections. It is on by
	// default; a false value is persisted, so the zero value cannot mean "unset".
	RecordTraffic bool `json:"recordTraffic"`
	// UIState remembers view-only preferences (folded groups, sorts, filters)
	// so the window reopens the way the user left it.
	UIState map[string]string `json:"uiState,omitempty"`
}

// State is the whole persisted document.
type State struct {
	// MatchTarget is populated on node snapshots, which omit the rule lists.
	MatchTarget      string             `json:"-"`
	InactiveProfiles []profileChoices   `json:"inactiveProfiles,omitempty"`
	Settings         Settings           `json:"settings"`
	Nodes            []Node             `json:"nodes"`
	Subscriptions    []Subscription     `json:"subscriptions"`
	RuleSources      []RuleSubscription `json:"ruleSources,omitempty"`
	// Groups are proxies the user added by hand; subscription groups live on
	// their Subscription so deleting it removes them too.
	Groups []Group `json:"groups,omitempty"`
}

// DefaultSettings returns a working baseline that never needs an upstream
// config file.
func DefaultSettings() Settings {
	return Settings{
		Mode:             ModeRule,
		MixedPort:        7890,
		Controller:       "127.0.0.1:9090",
		LogLevel:         "warning",
		TestURL:          "http://cp.cloudflare.com/generate_204",
		TestTimeout:      10000,
		AutoDelayMinutes: 5,
		Selected:         "GCLASH",
	}
}

// DefaultRules keeps rule mode usable before the user supplies a rule set. It
// avoids GEOIP/GEOSITE rules so a first launch never needs a geodata download
// before traffic can flow.
var DefaultRules = []string{
	"DOMAIN-SUFFIX,local,DIRECT",
	"DOMAIN-SUFFIX,localhost,DIRECT",
	"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve",
	"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
	"IP-CIDR,172.16.0.0/12,DIRECT,no-resolve",
	"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve",
	"IP-CIDR6,::1/128,DIRECT,no-resolve",
	"MATCH,GCLASH",
}

// Store persists State and notifies listeners about changes.
type Store struct {
	mu     sync.Mutex
	path   string
	state  State
	saveMu sync.Mutex // serializes updates, including validation of a draft
	draft  bool
	// hasRecordTraffic remembers whether the loaded document contained the
	// recordTraffic key, so the setting can default to on.
	hasRecordTraffic bool
	// Node lists refresh much more frequently than the routing data.
	matchTarget string
}

// Path reports the JSON document backing the store.
func (s *Store) Path() string { return s.path }

// Dir reports the configuration directory used by the store.
func (s *Store) Dir() string { return filepath.Dir(s.path) }

// Open loads the state document, creating defaults on first run. An empty
// directory resolves GCLASH_HOME first, then the platform config directory.
func Open(directory string) (*Store, error) {
	if directory == "" {
		directory = os.Getenv("GCLASH_HOME")
	}
	if directory == "" {
		directory, _ = os.UserConfigDir()
		directory = filepath.Join(directory, "gclash")
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, err
	}
	store := &Store{path: filepath.Join(directory, "gclash.json"), state: State{Settings: DefaultSettings()}}
	data, err := os.ReadFile(store.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &store.state); err != nil {
			return nil, fmt.Errorf("gclash: read %s: %w", store.path, err)
		}
		store.hasRecordTraffic = bytes.Contains(data, []byte(`"recordTraffic"`))
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}
	changed := store.normalize()
	if changed || errors.Is(err, os.ErrNotExist) {
		if err := store.save(); err != nil {
			return nil, err
		}
	}
	return store, nil
}

func (s *Store) normalize() bool {
	changed := false
	defaults := DefaultSettings()
	if s.state.Settings.MixedPort <= 0 {
		changed = true
		s.state.Settings.MixedPort = defaults.MixedPort
	}
	if s.state.Settings.Controller == "" {
		changed = true
		s.state.Settings.Controller = defaults.Controller
	}
	if s.state.Settings.TestURL == "" {
		changed = true
		s.state.Settings.TestURL = defaults.TestURL
	}
	if s.state.Settings.TestTimeout <= 0 {
		changed = true
		s.state.Settings.TestTimeout = defaults.TestTimeout
	}
	if s.state.Settings.AutoDelayMinutes < 1 {
		s.state.Settings.AutoDelayMinutes = defaults.AutoDelayMinutes
		changed = true
	}
	if s.state.Settings.LogLevel == "" {
		changed = true
		s.state.Settings.LogLevel = defaults.LogLevel
	}
	if stack := s.state.Settings.TunStackOrDefault(); s.state.Settings.TunStack != stack {
		s.state.Settings.TunStack = stack
		changed = true
	}
	switch s.state.Settings.Mode {
	case ModeRule, ModeGlobal, ModeDirect:
	default:
		changed = true
		s.state.Settings.Mode = ModeRule
	}
	if s.state.Settings.Selected == "" {
		changed = true
		s.state.Settings.Selected = GroupName
	}
	// Preserve the active TUN fallback on upgrade, then use a single choice
	// for both kinds of ingress. A view preference never changes routing.
	if group := s.state.Settings.TunGroup; group != "" {
		if s.state.Settings.Tun && group != GroupName && group != GlobalModeGroup {
			s.state.Settings.Selected = group
		}
		s.state.Settings.TunGroup = ""
		changed = true
	}
	// Documents written before the switch existed carry no recordTraffic key.
	// Recording is the default, so only an explicit false turns it off.
	if !s.hasRecordTraffic {
		changed = true
		s.hasRecordTraffic = true
		s.state.Settings.RecordTraffic = true
	}
	// Older builds prefixed every node name with its subscription label
	// ("Lan · 香港-直连"), which pushed the real name out of the UI cards.
	subNames := make(map[string]string, len(s.state.Subscriptions))
	for _, sub := range s.state.Subscriptions {
		if sub.Name != "" {
			subNames[sub.ID] = sub.Name
		}
	}
	names := make(map[string]bool, len(s.state.Nodes))
	for index := range s.state.Nodes {
		node := &s.state.Nodes[index]
		if node.ID == "" {
			changed = true
			node.ID = newID()
		}
		originalName := node.Name
		if label := subNames[node.SubID]; label != "" {
			node.Name = strings.TrimPrefix(node.Name, label+" · ")
		}
		node.Name = uniqueName(names, node.Name, node.Type)
		changed = changed || node.Name != originalName
		if node.Created.IsZero() {
			changed = true
			node.Created = time.Now()
		}
	}
	for index := range s.state.RuleSources {
		source := &s.state.RuleSources[index]
		if source.ID == "" {
			changed = true
			source.ID = newID()
		}
		if source.Name == "" {
			changed = true
			source.Name = SubscriptionName(source.URL)
		}
		if source.Interval < 0 {
			changed = true
			source.Interval = 0
		}
	}
	for index := range s.state.Subscriptions {
		if s.state.Subscriptions[index].ID == "" {
			changed = true
			s.state.Subscriptions[index].ID = newID()
		}
		// Older builds stored the whole URL, or its host, as the label, which
		// then stood in for a name. Both collapse to the downloaded file name;
		// a hand-picked name is left alone.
		sub := &s.state.Subscriptions[index]
		label := strings.TrimSpace(sub.Name)
		if label == "" || strings.Contains(label, "://") || label == urlHost(sub.URL) {
			name := SubscriptionName(sub.URL)
			changed = changed || name != sub.Name
			sub.Name = name
		}
	}
	return changed
}

func uniqueName(used map[string]bool, name, kind string) string {
	if name == "" {
		name = kind
	}
	if !used[name] {
		used[name] = true
		return name
	}
	for suffix := 2; ; suffix++ {
		candidate := name + " " + strconv.Itoa(suffix)
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
}

// Snapshot returns a deep copy of the current state.
func (s *Store) Snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.clone()
}

// Counts returns the sidebar totals without copying subscription data.
func (s *Store) Counts() (nodes, subscriptions int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.state.Nodes), len(s.state.Subscriptions)
}

// SubscriptionSummaries returns scheduling and display data without the
// downloaded groups, rules or rename maps.
func (s *Store) SubscriptionSummaries() []Subscription {
	s.mu.Lock()
	defer s.mu.Unlock()
	subs := slices.Clone(s.state.Subscriptions)
	for i := range subs {
		subs[i].LocalYAML, subs[i].Overrides = "", Overrides{}
		subs[i].Options, subs[i].SubRules = nil, nil
		subs[i].ProxyProviders = nil
		subs[i].Groups, subs[i].Rules, subs[i].RuleProviders, subs[i].Renames = nil, nil, nil, nil
	}
	return subs
}

// SubscriptionForEdit omits the parsed document and unrelated profiles.
func (s *Store) SubscriptionForEdit(id string) (Subscription, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sub := range s.state.Subscriptions {
		if sub.ID != id {
			continue
		}
		sub.Groups, sub.Rules, sub.Options, sub.SubRules = nil, nil, nil, nil
		sub.ProxyProviders, sub.RuleProviders, sub.Renames = nil, nil, nil
		sub.Overrides = sub.Overrides.clone()
		return sub, i, len(s.state.Subscriptions)
	}
	return Subscription{}, -1, len(s.state.Subscriptions)
}

func (s *Store) subscriptionForRefresh(id string) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sub := range s.state.Subscriptions {
		if sub.ID == id {
			sub.Overrides = Overrides{}
			sub.Options, sub.SubRules = nil, nil
			sub.ProxyProviders = nil
			sub.Rules, sub.RuleProviders, sub.Groups = nil, nil, nil
			sub.Renames = maps.Clone(sub.Renames)
			return sub, true
		}
	}
	return Subscription{}, false
}

// RuleSourceSummary keeps the count without retaining the source's rule list.
type RuleSourceSummary struct {
	RuleSubscription
	RuleCount int
}

func (s *Store) RuleSourceSummaries() []RuleSourceSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RuleSourceSummary, len(s.state.RuleSources))
	for i, source := range s.state.RuleSources {
		out[i] = RuleSourceSummary{source, len(source.Rules)}
		out[i].Rules = nil
	}
	return out
}

// NodeByID returns a display node without its proxy configuration.
func (s *Store) NodeByID(id string) (Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, node := range s.state.Nodes {
		if node.ID == id {
			node.Config = nil
			return node, true
		}
	}
	return Node{}, false
}

// NodeSnapshot returns the fields used by node lists and selectors. Cards
// can outlive a refresh, so omit proxy credentials and routing payloads.
func (s *Store) NodeSnapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := func(src []Group) []Group {
		out := slices.Clone(src)
		for i := range out {
			out[i].Config = nil
			for _, key := range []string{"hidden", "use", "include-all", "include-all-proxies", "include-all-providers", "filter", "exclude-filter", "exclude-type"} {
				if value, ok := src[i].Config[key]; ok {
					if out[i].Config == nil {
						out[i].Config = make(map[string]any)
					}
					if key == "use" {
						value = slices.Clone(providerNames(value))
					}
					out[i].Config[key] = value
				}
			}
			out[i].Proxies = slices.Clone(out[i].Proxies)
		}
		return out
	}
	settings := s.state.Settings
	out := State{
		Settings:      Settings{Mode: settings.Mode, Tun: settings.Tun, Selected: settings.Selected, GroupSelections: maps.Clone(settings.GroupSelections)},
		Nodes:         slices.Clone(s.state.Nodes),
		Groups:        groups(s.state.Groups),
		Subscriptions: slices.Clone(s.state.Subscriptions),
	}
	if s.matchTarget == "" {
		s.matchTarget, _ = s.state.scopedProfiles().matchOutbound()
	}
	out.MatchTarget = s.matchTarget
	for i := range out.Nodes {
		out.Nodes[i].Config = nil
	}
	for i := range out.Subscriptions {
		sub := &out.Subscriptions[i]
		sub.Overrides = Overrides{}
		sub.Options, sub.SubRules = nil, nil
		sub.LocalYAML = ""
		sub.Groups = groups(sub.Groups)
		if len(sub.ProxyProviders) > 0 {
			keys := make(proxyProviders, len(sub.ProxyProviders))
			for name := range sub.ProxyProviders {
				keys[name] = nil
			}
			sub.ProxyProviders = keys
		}
		sub.Rules, sub.RuleProviders, sub.Renames = nil, nil, nil
	}
	return out
}

// statusSettings reads the fields needed for status updates without copying
// nodes, subscriptions or rules on every tick.
func (s *Store) statusSettings() (mode Mode, mixedPort int, tun bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings := &s.state.Settings
	return settings.Mode, settings.MixedPort, settings.Tun
}

// SettingsSnapshot reads the editable settings without cloning subscription payloads.
func (s *Store) SettingsSnapshot() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Settings.clone()
}

func (s Settings) clone() Settings {
	s.SystemProxyBypassList = slices.Clone(s.SystemProxyBypassList)
	if s.TunOptions != nil {
		options := s.EffectiveTunOptions()
		s.TunOptions = &options
	}
	s.Chain.Hops = slices.Clone(s.Chain.Hops)
	s.RuleSet = slices.Clone(s.RuleSet)
	s.Overrides = s.Overrides.clone()
	s.ExtraRules = slices.Clone(s.ExtraRules)
	s.GroupSelections = maps.Clone(s.GroupSelections)
	s.GroupTestURLs = maps.Clone(s.GroupTestURLs)
	s.UIState = maps.Clone(s.UIState)
	return s
}

func (s State) clone() State {
	copyState := s
	copyState.Settings = s.Settings.clone()
	copyState.Groups = cloneGroups(s.Groups)
	copyState.InactiveProfiles = slices.Clone(s.InactiveProfiles)
	for i, p := range s.InactiveProfiles {
		copyState.InactiveProfiles[i].Groups = maps.Clone(p.Groups)
		copyState.InactiveProfiles[i].TestURLs = maps.Clone(p.TestURLs)
		copyState.InactiveProfiles[i].GroupUI = maps.Clone(p.GroupUI)
		copyState.InactiveProfiles[i].IDs = slices.Clone(p.IDs)
	}
	copyState.Nodes = make([]Node, len(s.Nodes))
	for index, node := range s.Nodes {
		copyState.Nodes[index] = node.clone()
	}
	copyState.Subscriptions = append([]Subscription(nil), s.Subscriptions...)
	copyState.RuleSources = make([]RuleSubscription, len(s.RuleSources))
	for index, source := range s.RuleSources {
		copyState.RuleSources[index] = source
		copyState.RuleSources[index].Rules = append([]string(nil), source.Rules...)
	}
	for index, sub := range s.Subscriptions {
		copyState.Subscriptions[index].Overrides = sub.Overrides.clone()
		if sub.Options != nil {
			copyState.Subscriptions[index].Options = normalizeYAML(sub.Options).(map[string]any)
		}
		copyState.Subscriptions[index].SubRules = maps.Clone(sub.SubRules)
		for name, rules := range sub.SubRules {
			copyState.Subscriptions[index].SubRules[name] = slices.Clone(rules)
		}
		copyState.Subscriptions[index].Groups = cloneGroups(sub.Groups)
		copyState.Subscriptions[index].Renames = maps.Clone(sub.Renames)
		if sub.Rules != nil {
			copyState.Subscriptions[index].Rules = append([]string(nil), sub.Rules...)
		}
		copyState.Subscriptions[index].ProxyProviders = sub.ProxyProviders.clone()
		copyState.Subscriptions[index].RuleProviders = cloneRuleProviders(sub.RuleProviders)
	}
	return copyState
}

func (n Node) clone() Node {
	copyNode := n
	if n.Config != nil {
		copyNode.Config = make(map[string]any, len(n.Config))
		for key, value := range n.Config {
			copyNode.Config[key] = normalizeYAML(value)
		}
	}
	return copyNode
}

// Update mutates the state under the store lock and persists the result.
func (s *Store) Update(fn func(*State) error) error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	// A failed edit discards the whole isolated draft, so it needs no
	// additional copy of all node options and rule lists.
	if s.draft {
		if err := fn(&s.state); err != nil {
			return err
		}
		s.normalize()
		s.matchTarget = ""
		return nil
	}
	previous := s.state.clone()
	if err := fn(&s.state); err != nil {
		s.state = previous
		return err
	}
	s.normalize()
	s.matchTarget = ""
	if err := s.save(); err != nil {
		s.state = previous
		return err
	}
	return nil
}

// Called at open or with exclusive access to state.
func (s *Store) save() error {
	return saveState(s.path, s.state)
}

func saveState(path string, state State) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	defer os.Remove(temp)
	return os.Rename(temp, path)
}

// SetSettings replaces the settings block.
func (s *Store) SetSettings(settings Settings) error {
	return s.Update(func(state *State) error {
		state.Settings = settings
		return nil
	})
}

// SetMode stores the tunnel mode.
func (s *Store) SetMode(mode Mode) error {
	return s.Update(func(state *State) error {
		state.Settings.Mode = mode
		return nil
	})
}

// DeleteNode removes a node by ID.
func (s *Store) DeleteNode(id string) error {
	return s.Update(func(state *State) error {
		for index := range state.Nodes {
			if state.Nodes[index].ID != id {
				continue
			}
			state.Nodes = slices.Delete(state.Nodes, index, index+1)
			return nil
		}
		return os.ErrNotExist
	})
}

// AddSubscription stores a subscription record.
func (s *Store) AddSubscription(sub Subscription) (string, error) {
	if sub.ID == "" {
		sub.ID = newID()
	}
	if sub.Name == "" {
		sub.Name = SubscriptionName(sub.URL)
	}
	sub.Enabled = true
	err := s.Update(func(state *State) error {
		defer state.switchProfile(state.ActiveProfiles())
		for index := range state.Subscriptions {
			if state.Subscriptions[index].ID == sub.ID {
				state.Subscriptions[index] = sub
				return nil
			}
		}
		state.Subscriptions = append(state.Subscriptions, sub)
		return nil
	})
	return sub.ID, err
}

// SetSubscriptionUserInfo records the quota header the server sent with the
// latest download, so the card can show the plan's traffic and expiry.
func (s *Store) SetSubscriptionUserInfo(id string, info SubscriptionUserInfo) error {
	return s.Update(func(state *State) error {
		for index := range state.Subscriptions {
			if state.Subscriptions[index].ID != id {
				continue
			}
			state.Subscriptions[index].setUserInfo(info)
			return nil
		}
		return fmt.Errorf("gclash: subscription %s does not exist", id)
	})
}

func (sub *Subscription) setUserInfo(info SubscriptionUserInfo) {
	sub.ServerInterval, sub.HomePage = info.ServerInterval, info.HomePage
	sub.Upload = info.Upload
	sub.Download = info.Download
	sub.TrafficTotal = info.Total
	if info.Expire > 0 {
		sub.ExpireAt = time.Unix(info.Expire, 0)
	} else {
		sub.ExpireAt = time.Time{}
	}
}

// SetSubscriptionFileName records the file name of a downloaded subscription
// document. While the label is still the automatic one — empty, the name
// derived from the URL, or the previously downloaded file — the label adopts
// the new file name, so a card never falls back to a URL.
func (s *Store) SetSubscriptionFileName(id, file string) error {
	file = strings.TrimSpace(file)
	if file == "" {
		return nil
	}
	return s.Update(func(state *State) error {
		for index := range state.Subscriptions {
			sub := &state.Subscriptions[index]
			if sub.ID != id {
				continue
			}
			sub.setFileName(file)
			return nil
		}
		return fmt.Errorf("gclash: subscription %s does not exist", id)
	})
}

func (sub *Subscription) setFileName(file string) {
	label := strings.TrimSpace(sub.Name)
	automatic := label == "" || label == sub.FileName || label == SubscriptionName(sub.URL)
	sub.FileName = file
	if automatic {
		sub.Name = file
	}
}

// TunStackOrDefault returns the configured TUN stack, falling back to mixed.
func (s Settings) TunStackOrDefault() string {
	switch s.TunStack {
	case "gvisor", "system", "mixed", "mips":
		return s.TunStack
	}
	return "mixed"
}

// ExportJSON renders the whole state document, secrets included, for backup.
func (s *Store) ExportJSON() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return json.MarshalIndent(s.state, "", "  ")
}

// ImportJSON replaces the persisted state with a backup document. The stored
// selection and rules come back exactly as they were exported.
func (s *Store) ImportJSON(data []byte) error {
	var incoming State
	if err := json.Unmarshal(data, &incoming); err != nil {
		return fmt.Errorf("gclash: 备份文件无法解析：%w", err)
	}
	if err := s.Update(func(state *State) error {
		*state = incoming
		return nil
	}); err != nil {
		return err
	}
	return nil
}

// BackupPath is where the auto backup lives inside the config directory.
func (s *Store) BackupPath() string { return filepath.Join(s.Dir(), "gclash.backup.json") }

// WriteBackup snapshots the state to gclash.backup.json next to the live file,
// keeping exactly one generation so a bad import can be undone by hand.
func (s *Store) WriteBackup() error {
	data, err := s.ExportJSON()
	if err != nil {
		return err
	}
	return os.WriteFile(s.BackupPath(), data, 0o600)
}

// SetSubscriptionEnabled includes or excludes a subscription and its nodes.
func (s *Store) SetSubscriptionEnabled(id string, enabled bool) error {
	return s.Update(func(state *State) error {
		for index := range state.Subscriptions {
			if state.Subscriptions[index].ID == id {
				previous := state.ActiveProfiles()
				state.Subscriptions[index].Enabled = enabled
				state.switchProfile(previous)
				return nil
			}
		}
		return fmt.Errorf("gclash: subscription %s does not exist", id)
	})
}

// DeleteSubscription removes a subscription and the nodes it owns.
func (s *Store) DeleteSubscription(id string) error {
	return s.Update(func(state *State) error {
		for index := range state.Subscriptions {
			if state.Subscriptions[index].ID != id {
				continue
			}
			previous := state.ActiveProfiles()
			state.Subscriptions = slices.Delete(state.Subscriptions, index, index+1)
			state.switchProfile(previous)
			state.InactiveProfiles = slices.DeleteFunc(state.InactiveProfiles, func(p profileChoices) bool { return slices.Contains(p.IDs, id) })
			state.Nodes = slices.DeleteFunc(state.Nodes, func(n Node) bool { return n.SubID == id })
			if len(state.Nodes) == 0 {
				state.Nodes = []Node{}
			}
			return nil
		}
		return os.ErrNotExist
	})
}

// ReplaceSubscriptionNodes swaps the nodes owned by a subscription.
func (s *Store) ReplaceSubscriptionNodes(id string, nodes []Node) error {
	return s.ReplaceSubscriptionNodesWithGroups(id, nodes, nil, nil)
}

// ReplaceSubscriptionNodesWithGroups also stores the subscription's proxy
// groups, keeping only members that are part of this node set.
func (s *Store) ReplaceSubscriptionNodesWithGroups(id string, nodes []Node, groups []Group, rules []string) error {
	return s.replaceSubscriptionDocument(id, parsedSubscription{nodes: nodes, groups: groups, rules: rules}, "", nil)
}

func (s *Store) replaceSubscriptionDocument(id string, document parsedSubscription, file string, info *SubscriptionUserInfo) error {
	nodes, groups := document.nodes, document.groups
	return s.Update(func(state *State) error {
		// A subscription can be removed while its download is in flight.
		index := slices.IndexFunc(state.Subscriptions, func(sub Subscription) bool { return sub.ID == id })
		if info != nil && index < 0 {
			return fmt.Errorf("gclash: subscription %s does not exist", id)
		}
		defer state.switchProfile(state.ActiveProfiles())
		previous := make(map[string]string)
		for _, node := range state.Nodes {
			if node.SubID == id {
				previous[providerName(node)] = node.Name
			}
		}
		kept := slices.DeleteFunc(state.Nodes, func(n Node) bool { return n.SubID == id })
		taken := map[string]bool{GroupName: true, GlobalModeGroup: true, "DIRECT": true, "REJECT": true, "PASS": true, "REJECT-DROP": true}
		for _, node := range kept {
			taken[node.Name] = true
		}
		members, choices := make(map[string]string), make(map[string]string)
		for i := range nodes {
			node := &nodes[i]
			node.SubID, node.Original = id, providerName(*node)
			label := node.Name
			node.Name = uniqueName(taken, label, node.Type)
			if node.Name != label {
				members[label] = node.Name
			}
			if old := previous[node.Original]; old != "" && old != node.Name {
				choices[old] = node.Name
			}
		}
		renameMembers(groups, members)
		state.renameChoices(id, choices)
		state.Nodes = append(kept, nodes...)
		if index >= 0 {
			sub := &state.Subscriptions[index]
			if info != nil {
				if name := strings.TrimSpace(file); name != "" {
					sub.setFileName(name)
				}
				sub.setUserInfo(*info)
			}
			sub.UpdatedAt = time.Now()
			sub.NodeCount = len(nodes)
			sub.LastError = ""
			sub.Groups = groups
			sub.Options, sub.SubRules = document.options, document.subRules
			sub.Rules = document.rules
			sub.RuleProviders = document.ruleProviders
			sub.ProxyProviders = document.proxyProviders
		}
		return nil
	})
}

// AddRuleSource stores a public rule document and enables it immediately.
func (s *Store) AddRuleSource(source RuleSubscription) (string, error) {
	if source.ID == "" {
		source.ID = newID()
	}
	if source.Name == "" {
		source.Name = SubscriptionName(source.URL)
	}
	source.Enabled = true
	err := s.Update(func(state *State) error {
		for _, existing := range state.RuleSources {
			if existing.URL == source.URL {
				return fmt.Errorf("gclash: rule source already exists")
			}
		}
		state.RuleSources = append(state.RuleSources, source)
		return nil
	})
	return source.ID, err
}

// SetRuleSourceEnabled includes or excludes a downloaded rule set.
func (s *Store) SetRuleSourceEnabled(id string, enabled bool) error {
	return s.Update(func(state *State) error {
		for index := range state.RuleSources {
			if state.RuleSources[index].ID == id {
				state.RuleSources[index].Enabled = enabled
				return nil
			}
		}
		return fmt.Errorf("gclash: rule source %s does not exist", id)
	})
}

// SetRuleSourceInterval changes a source's automatic update period in hours.
func (s *Store) SetRuleSourceInterval(id string, hours int) error {
	if hours < 0 || hours > 8760 {
		return fmt.Errorf("gclash: rule update interval must be between 0 and 8760 hours")
	}
	return s.Update(func(state *State) error {
		for index := range state.RuleSources {
			if state.RuleSources[index].ID == id {
				state.RuleSources[index].Interval = hours
				return nil
			}
		}
		return fmt.Errorf("gclash: rule source %s does not exist", id)
	})
}

// DeleteRuleSource removes a rule document and its cached rules.
func (s *Store) DeleteRuleSource(id string) error {
	return s.Update(func(state *State) error {
		for index := range state.RuleSources {
			if state.RuleSources[index].ID == id {
				state.RuleSources = slices.Delete(state.RuleSources, index, index+1)
				return nil
			}
		}
		return os.ErrNotExist
	})
}

// ReplaceRules atomically saves a successfully parsed rule document.
func (s *Store) ReplaceRules(id string, rules []string) error {
	return s.Update(func(state *State) error {
		for index := range state.RuleSources {
			if state.RuleSources[index].ID == id {
				state.RuleSources[index].Rules = append([]string(nil), rules...)
				state.RuleSources[index].UpdatedAt = time.Now()
				state.RuleSources[index].LastError = ""
				return nil
			}
		}
		return fmt.Errorf("gclash: rule source %s does not exist", id)
	})
}

// MarkRuleSourceUpdated records a successful provider-side update timestamp.
func (s *Store) MarkRuleSourceUpdated(id string) error {
	return s.Update(func(state *State) error {
		for index := range state.RuleSources {
			if state.RuleSources[index].ID == id {
				state.RuleSources[index].UpdatedAt = time.Now()
				state.RuleSources[index].LastError = ""
				return nil
			}
		}
		return fmt.Errorf("gclash: rule source %s does not exist", id)
	})
}

// SetRuleSourceError reports a failed update without touching cached rules.
func (s *Store) SetRuleSourceError(id string, failure error) error {
	return s.Update(func(state *State) error {
		for index := range state.RuleSources {
			if state.RuleSources[index].ID == id {
				state.RuleSources[index].LastError = failure.Error()
				return nil
			}
		}
		return fmt.Errorf("gclash: rule source %s does not exist", id)
	})
}

// SetSubscriptionError records a failed refresh.
func (s *Store) SetSubscriptionError(id string, failure error) error {
	return s.recordRefreshError(Subscription{ID: id}, failure)
}
func (s *Store) recordRefreshError(target Subscription, failure error) error {
	id := target.ID
	return s.Update(func(state *State) error {
		for index := range state.Subscriptions {
			if state.Subscriptions[index].ID != id {
				continue
			}
			if (target.URL != "" || target.LocalYAML != "") && !state.Subscriptions[index].sameRequest(target) {
				return errStaleSubscription
			}
			if failure == nil {
				state.Subscriptions[index].LastError = ""
			} else {
				state.Subscriptions[index].LastError = failure.Error()
			}
		}
		return nil
	})
}

// newID returns a short unique identifier.
func newID() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatUint(idCounter.Add(1), 10)
}

var idCounter atomic.Uint64

// ParseLink converts a share link into a node. Only schemes that mihomo can
// consume without extra dependencies are handled here.
func ParseLink(link string) (Node, error) {
	link = strings.TrimSpace(link)
	scheme, _, ok := strings.Cut(link, "://")
	if !ok {
		return Node{}, fmt.Errorf("gclash: %q is not a share link", link)
	}
	node := Node{Type: strings.ToLower(scheme), Config: map[string]any{}, Name: linkName(link)}
	body, _, _ := strings.Cut(link[len(scheme)+3:], "#")
	var err error
	switch node.Type {
	case "ss":
		err = parseShadowsocks(node.Config, "ss://"+body)
	case "ssr":
		err = parseSSR(&node, body)
	case "vmess", "vless", "hysteria", "hy", "hysteria2", "hy2", "tuic", "wireguard", "wg", "anytls", "trojan":
		err = parseShareEndpoint(&node, body)
	case "socks", "socks5", "http", "https":
		parsed, parseErr := url.Parse(link)
		if parseErr != nil {
			return Node{}, fmt.Errorf("无效的 %s 地址", node.Type)
		}
		node.Config["server"] = parsed.Hostname()
		node.Config["port"] = portNumber(parsed.Port())
		switch node.Type {
		case "socks":
			node.Type = "socks5"
		case "https":
			node.Type = "http"
			node.Config["tls"] = true
		}
		if parsed.User != nil {
			node.Config["username"] = parsed.User.Username()
			if password, ok := parsed.User.Password(); ok {
				node.Config["password"] = password
			}
		}
	default:
		return Node{}, fmt.Errorf("gclash: unsupported link scheme %q", scheme)
	}
	if err != nil {
		return Node{}, err
	}
	node.Server, _ = node.Config["server"].(string)
	node.Port = intValue(node.Config["port"])
	if node.Server == "" || node.Port <= 0 || node.Port > 65535 {
		return Node{}, fmt.Errorf("gclash: %s link has no usable server address", node.Type)
	}
	if node.Name == "" {
		node.Name = node.Server
	}
	return node, nil
}

// linkName returns the URL fragment used as a display name.
func linkName(link string) string {
	_, fragment, found := strings.Cut(link, "#")
	if !found {
		return ""
	}
	name, err := url.PathUnescape(strings.TrimSpace(fragment))
	if err != nil {
		return strings.TrimSpace(fragment)
	}
	return strings.TrimSpace(name)
}

// parseShadowsocks accepts ss://base64(method:password@host:port)?plugin...#name
func parseShadowsocks(config map[string]any, link string) error {
	body := strings.TrimPrefix(link, "ss://")
	body, _, _ = strings.Cut(body, "#")
	if queryIndex := strings.IndexByte(body, '?'); queryIndex >= 0 {
		query, _ := url.ParseQuery(body[queryIndex+1:])
		body = body[:queryIndex]
		applyQuery(config, query)
		if plugin := query.Get("plugin"); plugin != "" {
			parts := strings.Split(plugin, ";")
			opts := map[string]any{}
			for _, item := range parts[1:] {
				key, value, found := strings.Cut(item, "=")
				if key == "" {
					continue
				}
				if !found || value == "" {
					opts[key] = true
				} else {
					opts[key] = value
				}
			}
			switch parts[0] {
			case "obfs-local", "simple-obfs", "obfs":
				config["plugin"] = "obfs"
				config["plugin-opts"] = map[string]any{"mode": opts["obfs"], "host": opts["obfs-host"]}
			case "v2ray-plugin":
				config["plugin"] = "v2ray-plugin"
				if opts["mode"] == nil {
					opts["mode"] = "websocket"
				}
				config["plugin-opts"] = opts
			default:
				return fmt.Errorf("不支持的 SS 插件 %s", parts[0])
			}
		}
	}
	payload := body
	if decoded, err := tryBase64(body); err == nil {
		payload = decoded
	} else if index := strings.IndexByte(body, '@'); index >= 0 {
		// SIP002 user info form: ss://base64(method:password)@host:port
		if decoded, err := tryBase64(body[:index]); err == nil {
			payload = decoded + body[index:]
		}
	}
	at := strings.LastIndexByte(payload, '@')
	if at < 0 {
		return fmt.Errorf("gclash: ss link payload is malformed")
	}
	credentials, address := payload[:at], payload[at+1:]
	method, password, ok := strings.Cut(credentials, ":")
	if !ok || method == "" {
		return fmt.Errorf("gclash: ss link has no method")
	}
	host, port, err := net.SplitHostPort(strings.TrimSuffix(address, "/"))
	if err != nil {
		return fmt.Errorf("gclash: ss link has no server")
	}
	config["server"] = host
	config["port"] = portNumber(port)
	config["cipher"] = method
	config["password"] = password
	return nil
}

func portNumber(text string) int {
	number, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		return 0
	}
	return number
}

func intValue(value any) int {
	return portNumber(stringify(value))
}

func stringify(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	case int:
		return strconv.Itoa(typed)
	default:
		return fmt.Sprint(typed)
	}
}

// applyQuery maps the transport options of a share link into mihomo keys.
func applyQuery(config map[string]any, query url.Values) {
	if query == nil {
		return
	}
	if sni := query.Get("sni"); sni != "" {
		config["sni"] = sni
	}
	if peer := query.Get("peer"); peer != "" && query.Get("sni") == "" {
		config["sni"] = peer
	}
	if alpn := query.Get("alpn"); alpn != "" {
		config["alpn"] = strings.Split(alpn, ",")
	}
	if fp := query.Get("fp"); fp != "" {
		config["client-fingerprint"] = fp
	}
	if linkBool(cmp.Or(query.Get("allowInsecure"), query.Get("insecure"), query.Get("skip-cert-verify"), query.Get("allow-insecure"))) {
		config["skip-cert-verify"] = true
	}
	switch query.Get("type") {
	case "ws":
		config["network"] = "ws"
		options := map[string]any{}
		if path := query.Get("path"); path != "" {
			options["path"] = path
		}
		if host := query.Get("host"); host != "" {
			options["headers"] = map[string]any{"Host": host}
		}
		if len(options) > 0 {
			config["ws-opts"] = options
		}
	case "grpc":
		config["network"] = "grpc"
		if name := cmp.Or(query.Get("serviceName"), query.Get("path")); name != "" {
			config["grpc-opts"] = map[string]any{"grpc-service-name": name}
		}
	}
}

// ParseSubscription decodes a subscription body into nodes. Both base64
// encoded share link lists and mihomo/clash YAML proxy lists are supported.
func ParseSubscription(body []byte) ([]Node, error) {
	nodes, _, _, err := ParseSubscriptionDocument(body)
	return nodes, err
}

// ParseSubscriptionDocument is ParseSubscription plus the proxy-groups and the
// rules the document shipped.
func ParseSubscriptionDocument(body []byte) ([]Node, []Group, []string, error) {
	document, err := parseSubscriptionDocument(body)
	return document.nodes, document.groups, document.rules, err
}

func parseSubscriptionDocument(body []byte) (parsedSubscription, error) {
	raw := bytes.TrimSpace(body)
	if bytes.HasPrefix(raw, []byte("{")) || bytes.Contains(raw, []byte("proxies:")) || bytes.Contains(raw, []byte("proxy-providers:")) {
		return parseProxyDocument(body)
	}
	trimmed := string(raw)
	decoded, err := tryBase64(trimmed)
	if err != nil {
		decoded = trimmed
	}
	var nodes []Node
	for line := range strings.SplitSeq(decoded, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		node, err := ParseLink(line)
		if err != nil {
			continue
		}
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 {
		return parsedSubscription{}, fmt.Errorf("gclash: subscription contains no usable node")
	}
	return parsedSubscription{nodes: nodes}, nil
}
