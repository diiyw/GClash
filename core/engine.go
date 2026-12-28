package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// GroupName is the selector group GClash creates for the node list shown in
// the UI. GlobalModeGroup is mihomo's own selector, which decides the outbound
// while the tunnel runs in global mode.
const (
	GroupName       = "GCLASH"
	GlobalModeGroup = "GLOBAL"
)

// ProxyLabel returns the user-facing name of an outbound. The controller,
// routing rules and saved selections always use the original name.
func ProxyLabel(name string) string {
	if name == GroupName {
		return "默认出口"
	}
	return name
}

// Engine starts and controls the mihomo process. The GUI never links the core:
// configuration is written to a YAML file, mihomo is spawned as a child
// process, and every runtime operation goes through its RESTful API.
type Engine struct {
	// lifecycleMu serializes changes to the child process and system proxy.
	lifecycleMu     sync.Mutex
	routingRevision atomic.Uint64
	lifecycle       context.Context
	cancelLifecycle context.CancelFunc

	mu             sync.RWMutex
	store          *Store
	downloadConfig string
	configAt       string
	binary         string
	logPath        string
	proc           *process
	version        string
	lastError      string
	proxy          *sysProxyState
	client         *Client
	status         CoreStatus
	install        *Installer
	refreshes      map[string]subscriptionRefresh
	// streamCancel stops the /traffic, /memory, /logs and /connections
	// subscriptions of the running core.
	streamCancel     context.CancelFunc
	streamsDone      chan struct{}
	trafficStream    bool
	connectionStream bool
	memoryStream     bool
	logs             *LogStore
	statsMu          sync.Mutex
	traffic          *TrafficStore
	history          []HistorySample
	// appliedPort is the mixed-port the child process currently owns. A change
	// needs PUT /configs?force=true on a hot reload to re-create the listener.
	appliedPort  int
	tunActive    bool
	tunComponent *tunComponent
	bridge       *tunBridge

	// Enabled is false when GCLASH_NO_CORE is set. The UI then exercises the
	// store without starting the process, which keeps headless tests hermetic.
	Enabled bool
}

// CoreStatus caches the counters the overview renders, refreshed in the
// background so rendering never waits for the controller.
type CoreStatus struct {
	UploadRate         int64
	DownloadRate       int64
	UploadTotal        int64
	DownloadTotal      int64
	Connections        int
	Memory             uint64
	Mode               Mode
	ConnectionsHistory []HistorySample
	MemoryHistory      []HistorySample
	at                 time.Time
	lastUpload         int64
	lastDownload       int64
}

// HistorySample is one timestamped rate sample of the rolling traffic history.
type HistorySample struct {
	At   time.Time
	Up   int64
	Down int64
}

// HistorySpan matches zashboard's 60-second overview chart window. The two
// extra seconds are the same slack zashboard keeps for late stream samples.
const (
	HistorySpan       = 60 * time.Second
	historyBufferSpan = 2 * time.Second
)

// RateFloor is the minimum scale of the speed charts. zashboard uses
// 60 kB/s (decimal, not 60 KiB/s) so idle traffic stays at the baseline.
const RateFloor int64 = 60 * 1000

// appendRateSample stores a sample with e.mu held for writing.
func (e *Engine) appendRateSample(sample HistorySample) {
	e.history = append(e.history, sample)
	e.history = trimHistoryAt(e.history, sample.At)
}

// rateHistory copies the zashboard 60-second window plus two buffer points.
// The UI places each point at its own timestamp, matching TimeSeriesChart.
func rateHistory(samples []HistorySample, now time.Time) []HistorySample {
	cutoff := now.Add(-(HistorySpan + historyBufferSpan))
	first := 0
	for first < len(samples) && samples[first].At.Before(cutoff) {
		first++
	}
	if first == len(samples) {
		return nil
	}
	return append([]HistorySample(nil), samples[first:]...)
}

// trimHistoryAt keeps at most the chart window after the given timestamp.
func trimHistoryAt(samples []HistorySample, now time.Time) []HistorySample {
	cutoff := now.Add(-(HistorySpan + historyBufferSpan))
	keep := 0
	for keep < len(samples) && samples[keep].At.Before(cutoff) {
		keep++
	}
	if keep == 0 {
		return samples
	}
	length := copy(samples, samples[keep:])
	clear(samples[length:])
	return samples[:length]
}

// trimHistory keeps the chart window after the current wall-clock time.
func trimHistory(samples []HistorySample) []HistorySample {
	return trimHistoryAt(samples, time.Now())
}

// Status is the snapshot the UI renders.
type Status struct {
	Running            bool
	Mode               Mode
	SystemProxy        bool
	Tun                bool
	MixedPort          int
	UploadRate         int64
	DownloadRate       int64
	UploadTotal        int64
	DownloadTotal      int64
	Connections        int
	Memory             uint64
	Version            string
	Binary             string
	Error              string
	History            []HistorySample
	MemoryHistory      []HistorySample
	ConnectionsHistory []HistorySample
}

// NewEngine binds an engine to the given store.
func NewEngine(store *Store) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	engine := &Engine{
		lifecycle:       ctx,
		tunComponent:    platformTunComponent(),
		cancelLifecycle: cancel,
		store:           store,
		proxy:           newSysProxyState(store.Path()),
		Enabled:         os.Getenv("GCLASH_NO_CORE") == "",
	}
	engine.install = NewInstaller(store.Dir())
	engine.logs = NewLogStore(store.Dir())
	engine.traffic = NewTrafficStore()
	settings := store.SettingsSnapshot()
	engine.traffic.SetEnabled(settings.RecordTraffic)
	if engine.Enabled {
		engine.proxy.load()
		_ = engine.clearSystemProxy()
		engine.ReapStale()
	} else {
		engine.proxy.mark(settings.SystemProxy)
	}
	return engine
}

// Config reads the generated YAML on demand instead of retaining its rules.
func (e *Engine) Config() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	data, err := os.ReadFile(e.configAt)
	if err != nil {
		return ""
	}
	return string(data)
}

// ConfigPath reports the generated configuration file handed to the core.
func (e *Engine) ConfigPath() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.configAt
}

// LogPath reports the core log file.
func (e *Engine) LogPath() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.logPath
}

// Logs exposes the log store shared by the GUI and the core stream.
func (e *Engine) Logs() *LogStore { return e.logs }

// Log records a GUI side line.
func (e *Engine) Log(level, format string, args ...any) {
	if e.logs != nil {
		e.logs.AddGUI(level, fmt.Sprintf(format, args...))
	}
}

// Installer exposes the downloader that fetches a core build.
func (e *Engine) Installer() *Installer { return e.install }

// MissingCore reports whether no mihomo executable could be found, which is the
// trigger for the automatic install.
func (e *Engine) MissingCore() bool {
	_, err := ResolveBinary(e.store.SettingsSnapshot().CoreBinary, e.store.Dir())
	return err != nil
}

// InstallCore downloads a matching mihomo build into the app data directory and
// applies the configuration so the core comes up right away.
func (e *Engine) InstallCore(ctx context.Context) error {
	if !e.install.Start(ctx) {
		return errors.New("内核正在安装中")
	}
	if err := e.install.Wait(ctx); err != nil {
		return err
	}
	if state := e.install.Status(); state.Failed {
		return errors.New(state.Message)
	}
	if version, err := e.DetectVersion(); err == nil {
		e.mu.Lock()
		e.version = version
		e.mu.Unlock()
	}
	return e.Apply()
}

// DetectVersion reads the version banner of the configured core executable.
// It runs `mihomo -v`, which is the only way to learn the version before the
// process is up; once it answers, RuntimeVersion takes over.
func (e *Engine) DetectVersion() (string, error) {
	binary, err := ResolveBinary(e.store.SettingsSnapshot().CoreBinary, e.store.Dir())
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	version, err := CoreVersion(ctx, binary)
	if err != nil {
		return "", err
	}
	e.mu.Lock()
	e.binary = binary
	if e.version == "" {
		e.version = version
	}
	e.mu.Unlock()
	return version, nil
}

// RuntimeVersion reports the version of the running core process. It is empty
// until the process answers, and comes from the REST API so it always matches
// the binary that is actually running.
func (e *Engine) RuntimeVersion() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.version
}

// BuildConfig renders a mihomo YAML document from the store state.
func BuildConfig(state State) (string, error) {
	config, err := buildConfig(state, 0, nil)
	return config.text, err
}

// Only the part before the routing section is needed by download probes.
type runtimeConfig struct {
	text         string
	routingStart int
}

func buildConfig(state State, tunFD int, bridge *tunBridge) (runtimeConfig, error) {
	var builder strings.Builder
	settings := state.Settings
	writef := func(format string, args ...any) {
		fmt.Fprintf(&builder, format+"\n", args...)
	}
	writef("mixed-port: %d", settings.MixedPort)
	writef("allow-lan: %t", settings.AllowLan)
	writef("bind-address: '*'")
	writef("mode: %s", string(settings.Mode))
	writef("log-level: %s", settings.LogLevel)
	writef("ipv6: %t", settings.IPv6)
	writef("unified-delay: %t", settings.UnifiedDelay)
	writef("external-controller: %s", settings.Controller)
	if settings.Secret != "" {
		writef("secret: %q", settings.Secret)
	}
	if settings.Tun {
		builder.WriteString(tunSniffer)
	}
	if bridge != nil {
		if bridge.uplink != "" {
			writef("interface-name: %q", bridge.uplink)
		}
		writef("listeners:")
		writef("  - name: %s", tunBridgeName)
		writef("    type: socks")
		writef("    listen: 127.0.0.1")
		writef("    port: %d", bridge.SOCKS)
		writef("    udp: true")
		settings.Tun = false
	}
	writef("profile:")
	writef("  store-selected: true")
	writef("  store-fake-ip: true")
	writef("dns:")
	if bridge != nil {
		writef("  listen: 127.0.0.1:%d", bridge.DNS)
	}
	writef("  enable: true")
	writef("  ipv6: %t", settings.IPv6)
	writef("  enhanced-mode: fake-ip")
	writef("  fake-ip-range: 198.18.0.1/16")
	writef("  nameserver:")
	writef("    - 223.5.5.5")
	writef("    - 119.29.29.29")
	writef("  fallback:")
	writef("    - 8.8.8.8")
	writef("    - 1.1.1.1")
	writef("  fallback-filter:")
	writef("    geoip: false")
	device := settings.tunConfig()
	device.FileDescriptor = tunFD
	tun, err := yaml.Marshal(map[string]tunConfig{"tun": device})
	if err != nil {
		return runtimeConfig{}, err
	}
	builder.Write(tun)

	nodes := configNodes(state)
	// dialer-proxy must resolve to something mihomo knows, otherwise it aborts
	// with "dialer-proxy not found". Groups are collected before the proxies are
	// written so the check sees them all.
	groups := configGroups(state, nodes)
	names := map[string]bool{"DIRECT": true, "REJECT": true, "PASS": true}
	for _, node := range nodes {
		names[node.Name] = true
	}
	for _, group := range groups {
		names[group.Name] = true
	}
	if len(nodes) > 0 {
		writef("proxies:")
		// yaml.v3 retains events until Marshal returns. Bound the event
		// queue by encoding consecutive chunks of the same YAML sequence.
		const batchSize = 32
		proxies := make([]proxyConfig, min(len(nodes), batchSize))
		for batch := range slices.Chunk(nodes, batchSize) {
			for i, node := range batch {
				proxies[i] = proxyYAML(node, names)
			}
			encoded, err := yaml.Marshal(proxies[:len(batch)])
			if err != nil {
				return runtimeConfig{}, fmt.Errorf("gclash: encode proxies: %w", err)
			}
			for line := range bytes.Lines(encoded) {
				builder.WriteString("  ")
				builder.Write(line)
			}
		}
	}
	writef("proxy-groups:")
	for _, line := range groupLines(append(groups, defaultGroup(nodes, groups))) {
		writef("%s", line)
	}
	routingStart := builder.Len()
	providers := publicRuleProviders(state)
	rules := make([]string, 0, ruleCapacity(state))
	size := len("rules:\n")
	forEachRule(state, providers, func(entry RuleEntry) {
		rules = append(rules, entry.Rule)
		size += len(entry.Rule) + len("  - \"\"\n")
	})
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for name, provider := range sub.RuleProviders {
			alias := subscriptionRuleProviderName(sub, name)
			providers[alias] = provider
		}
	}
	if err := writeRuleProviders(&builder, providers); err != nil {
		return runtimeConfig{}, fmt.Errorf("gclash: encode rule providers: %w", err)
	}
	// Flat lists avoid allocating a YAML encoder event per rule.
	builder.Grow(size)
	builder.WriteString("rules:\n")
	var quoted []byte
	for _, rule := range rules {
		builder.WriteString("  - ")
		if !utf8.ValidString(rule) {
			// Preserve the YAML encoder's binary representation for non-UTF-8.
			encoded, err := yaml.Marshal(rule)
			if err != nil {
				return runtimeConfig{}, err
			}
			builder.Write(encoded)
			continue
		}
		quoted = strconv.AppendQuote(quoted[:0], rule)
		builder.Write(quoted)
		builder.WriteByte('\n')
	}
	return runtimeConfig{text: builder.String(), routingStart: routingStart}, nil
}

// RoutingRevision lets the tray skip fetching selectors on unchanged frames.
// Publish after a routing operation, including any rollback, has finished.
func (e *Engine) RoutingRevision() uint64 { return e.routingRevision.Load() }

// SelectorGroups lists the picker's groups for the current mode. Prefer the
// live members and choices, and fall back to the saved configuration offline.
func (e *Engine) SelectorGroups(state State) []CoreProxy {
	if state.Settings.Mode == ModeDirect {
		return nil
	}
	active := e.activeSelectors()
	settings := state.Settings
	groups := configuredSelectors(state)
	selectors := make([]CoreProxy, 0, len(groups))
	for _, group := range groups {
		if proxy, ok := active[group.Name]; ok {
			selectors = append(selectors, proxy)
			continue
		}
		selected := settings.GroupSelections[group.Name]
		if group.Name == GroupName {
			selected = settings.Selected
		}
		selectors = append(selectors, CoreProxy{Name: group.Name, All: group.Proxies, Now: selected})
	}
	return selectors
}

func configuredSelectors(state State) []Group {
	nodes := configNodes(state)
	groups := configGroups(state, nodes)
	if state.Settings.Mode == ModeGlobal {
		members := []string{"DIRECT", "REJECT"}
		for _, node := range nodes {
			members = append(members, node.Name)
		}
		for _, group := range groups {
			members = append(members, group.Name)
		}
		members = append(members, GroupName)
		return []Group{{Name: GlobalModeGroup, Type: "select", Proxies: members}}
	}
	selectors := []Group{defaultGroup(nodes, groups)}
	for _, group := range groups {
		if group.Type == "select" {
			selectors = append(selectors, group)
		}
	}
	// Lead with the selector used by MATCH, including in the tray.
	target := state.MatchTarget
	if target == "" {
		target, _ = state.matchOutbound()
	}
	for i, group := range selectors {
		if group.Name == target {
			copy(selectors[1:i+1], selectors[:i])
			selectors[0] = group
			break
		}
	}
	return selectors
}

func defaultGroup(nodes []Node, groups []Group) Group {
	group := Group{Name: GroupName, Type: "select"}
	if len(nodes) > 0 {
		for _, node := range nodes {
			group.Proxies = append(group.Proxies, node.Name)
		}
		for _, candidate := range groups {
			group.Proxies = append(group.Proxies, candidate.Name)
		}
	}
	group.Proxies = append(group.Proxies, "DIRECT")
	return group
}

// rulesFor returns the rule list, letting a custom rule set replace the
// built-in local traffic rules without ever dropping the final MATCH.
func rulesFor(settings Settings) []string {
	if len(settings.RuleSet) == 0 {
		return DefaultRules
	}
	rules := make([]string, 0, len(settings.RuleSet)+1)
	for _, rule := range settings.RuleSet {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		if strings.HasPrefix(rule, "MATCH,") {
			continue
		}
		rules = append(rules, rule)
	}
	rules = append(rules, "MATCH,"+GroupName)
	return rules
}

// configGroups flattens the proxy-groups of every enabled subscription plus the
// hand-made ones and keeps only members that actually exist. A group that ends
// up empty, or that only referenced other dropped groups, is removed: mihomo
// refuses to start on a dangling group member.
func configGroups(state State, nodes []Node) []Group {
	candidates := make([]Group, 0, len(state.Groups)+4)
	seen := map[string]bool{}
	add := func(group Group) {
		if group.Name == "" || seen[group.Name] || len(group.Proxies) == 0 {
			return
		}
		seen[group.Name] = true
		candidates = append(candidates, group)
	}
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for _, group := range sub.Groups {
			add(group)
		}
	}
	for _, group := range state.Groups {
		add(group)
	}
	if len(candidates) == 0 {
		return nil
	}

	// known holds every name a member may legally point at. It starts by
	// assuming all groups survive and shrinks until it stops changing, which
	// removes a group together with everything that only referenced it.
	known := map[string]bool{}
	for _, builtin := range []string{"DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"} {
		known[builtin] = true
	}
	for _, node := range nodes {
		known[node.Name] = true
	}
	for _, group := range candidates {
		known[group.Name] = true
	}

	surviving := candidates
	for round := 0; round <= len(candidates); round++ {
		next := make([]Group, 0, len(surviving))
		alive := map[string]bool{}
		for _, group := range surviving {
			kept := make([]string, 0, len(group.Proxies))
			for _, member := range group.Proxies {
				if known[member] {
					kept = append(kept, member)
				}
			}
			if len(kept) == 0 {
				continue
			}
			group.Proxies = kept
			next = append(next, group)
			alive[group.Name] = true
		}
		changed := len(next) != len(surviving)
		if !changed {
			surviving = next
			break
		}
		// Rebuild the allowed names without the groups that just disappeared.
		known = map[string]bool{}
		for _, builtin := range []string{"DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"} {
			known[builtin] = true
		}
		for _, node := range nodes {
			known[node.Name] = true
		}
		for name := range alive {
			known[name] = true
		}
		surviving = next
	}

	// Preserve the provider's member list. Adding every node to every selector
	// changes region-specific routing and breaks url-test/fallback groups.
	return surviving
}

// groupLines renders the proxy-groups block.
func groupLines(groups []Group) []string {
	lines := make([]string, 0, len(groups)*8)
	for _, group := range groups {
		lines = append(lines, fmt.Sprintf("  - name: %s", quoteIfNeeded(group.Name)))
		lines = append(lines, fmt.Sprintf("    type: %s", group.Type))
		if group.URL != "" {
			lines = append(lines, fmt.Sprintf("    url: %s", quoteIfNeeded(group.URL)))
		}
		if group.Interval > 0 {
			lines = append(lines, fmt.Sprintf("    interval: %d", group.Interval))
		}
		keys := make([]string, 0, len(group.Config))
		for key := range group.Config {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			lines = append(lines, fmt.Sprintf("    %s: %s", key, inlineScalar(group.Config[key])))
		}
		lines = append(lines, "    proxies:")
		for _, member := range group.Proxies {
			lines = append(lines, fmt.Sprintf("      - %s", quoteIfNeeded(member)))
		}
	}
	return lines
}

// inlineScalar renders a small option value on one line.
func inlineScalar(value any) string {
	switch typed := value.(type) {
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			parts = append(parts, fmt.Sprint(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case string:
		return quoteIfNeeded(typed)
	default:
		return fmt.Sprint(typed)
	}
}

// proxyConfig keeps the required fields first and encodes optional fields
// inline in the same YAML pass as the rest of the proxy list.
type proxyConfig struct {
	Name    string         `yaml:"name"`
	Type    string         `yaml:"type"`
	Server  string         `yaml:"server"`
	Port    int            `yaml:"port"`
	Options map[string]any `yaml:",inline"`
}

func proxyYAML(node Node, names map[string]bool) proxyConfig {
	server := node.Server
	if configured, ok := node.Config["server"].(string); ok && configured != "" {
		server = configured
	}
	port := node.Port
	if configured := intValue(node.Config["port"]); configured > 0 {
		port = configured
	}
	proxy := proxyConfig{Name: node.Name, Type: node.Type, Server: server, Port: port}
	for key, value := range node.Config {
		if value == nil {
			continue
		}
		switch key {
		case "name", "type", "server", "port":
			// These keys already have dedicated fields on proxyConfig.
			continue
		case "dialer-proxy":
			// Mihomo rejects references to nodes or groups that were filtered out.
			if name, ok := value.(string); ok && !names[name] {
				continue
			}
		}
		if proxy.Options == nil {
			proxy.Options = make(map[string]any, len(node.Config))
		}
		proxy.Options[key] = value
	}
	return proxy
}

func quoteIfNeeded(name string) string {
	if strings.ContainsAny(name, ":,{}[]#&*!|>'\"%@`") || strings.TrimSpace(name) != name {
		return strconv.Quote(name)
	}
	return name
}

func configNodes(state State) []Node {
	enabledSubs := make(map[string]bool, len(state.Subscriptions))
	for _, sub := range state.Subscriptions {
		enabledSubs[sub.ID] = sub.Enabled
	}
	available := make([]Node, 0, len(state.Nodes))
	for _, node := range state.Nodes {
		if node.Type != "" && node.Server != "" && (node.SubID == "" || enabledSubs[node.SubID]) {
			available = append(available, node)
		}
	}
	sort.SliceStable(available, func(i, j int) bool { return available[i].Name < available[j].Name })
	return available
}

// clientFor builds a controller client from the current settings.
func (e *Engine) clientFor(settings Settings) (*Client, error) {
	return NewClient(settings.Controller, settings.Secret)
}

// Apply writes the configuration and (re)starts the core so the store state
// reaches it. When the process already runs the configuration is reloaded
// through the API instead of a restart, which keeps connections alive.
func (e *Engine) Apply() error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	return e.apply()
}

func (e *Engine) apply() error {
	settings := e.store.SettingsSnapshot()
	if !settings.Tun || !e.Enabled || e.tunComponent == nil {
		return e.applyConfig(settings)
	}
	// Never prompt for privileges at login or on a subscription reload.
	// A missing helper must not take down ordinary proxy service.
	if e.tunComponent.ready() {
		err := e.applyConfig(settings)
		if e.Snapshot().Tun || e.lifecycle.Err() != nil {
			return err
		}
		if err == nil {
			err = errors.New("内核未能接管 TUN 网卡，请检查内核版本和日志")
		}
		e.Log("error", "TUN 启动失败，恢复普通代理：%v", err)
	}
	settings.Tun = false
	return e.applyConfig(settings)
}

func (e *Engine) applyConfig(settings Settings) error {
	defer e.routingRevision.Add(1)
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	client, err := e.clientFor(settings)
	if err != nil {
		e.setError(err)
		return err
	}
	e.mu.Lock()
	e.client = client
	previousPort := e.appliedPort
	e.mu.Unlock()
	force := e.ProcessAlive() && previousPort > 0 && previousPort != settings.MixedPort
	// The settings page can toggle recording at any time; Apply is what every
	// settings change funnels through, so the recorder tracks the store here.
	e.traffic.SetEnabled(settings.RecordTraffic)
	state := e.store.Snapshot()
	state.Settings = settings
	path, err := e.writeRuntimeConfig(state)
	if err != nil {
		e.setError(err)
		return err
	}
	if !e.Enabled {
		return nil
	}
	ctx, cancel := context.WithTimeout(e.lifecycle, 30*time.Second)
	defer cancel()
	e.Log("info", "应用配置：%s，模式 %s，混合端口 %d", path, settings.Mode, settings.MixedPort)
	if e.tunComponent != nil && e.ProcessAlive() && (settings.Tun != (e.proc.tunSession != nil) ||
		settings.Tun && (!e.tunActive || e.proc.tunIPv6 != settings.IPv6)) {
		_ = e.stopCore()
	}
	if e.ProcessAlive() {
		if err := e.reload(ctx, client, path, force, settings); err == nil {
			e.syncTunState(ctx, client, settings.Tun)
			e.mu.Lock()
			e.appliedPort = settings.MixedPort
			e.mu.Unlock()
			return e.applySystemProxy(settings)
		}
		// A hot reload can be rejected by a core that lost its state; fall
		// back to a clean restart rather than leaving a half applied config.
		_ = e.stopCore()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.start(ctx, client, path, settings); err != nil {
		e.setError(err)
		return err
	}
	e.syncTunState(ctx, client, settings.Tun)
	e.mu.Lock()
	e.appliedPort = settings.MixedPort
	e.mu.Unlock()
	e.Log("info", "内核已启动：%s（%s）", e.binary, e.version)
	return e.applySystemProxy(settings)
}

// writeConfig renders the configuration into the core home directory. The
// path has to live under that directory because the API refuses to load files
// from anywhere else.
func (e *Engine) writeConfig() (string, error) {
	state := e.store.Snapshot()
	if e.tunComponent != nil && e.Enabled && !e.tunActive {
		state.Settings.Tun = false
	}
	return e.writeRuntimeConfig(state)
}

func (e *Engine) writeRuntimeConfig(state State) (string, error) {
	fd := 0
	if e.Enabled && e.tunComponent != nil {
		if e.tunComponent.bridge {
			if err := e.prepareBridge(state.Settings); err != nil {
				return "", err
			}
		} else if state.Settings.Tun {
			fd = tunChildFD
		}
	}
	config, err := buildConfig(state, fd, e.bridge)
	if err != nil {
		return "", err
	}
	path := filepath.Join(e.store.Dir(), "config.yaml")
	// A newly launched core may still be reading the previous version
	// when a settings update writes another one. Publish only complete files.
	file, err := os.CreateTemp(e.store.Dir(), ".config-*.tmp")
	if err != nil {
		return "", err
	}
	_, writeErr := file.WriteString(config.text)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := os.Rename(file.Name(), path); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	// A substring alone would pin all of the generated rule providers.
	e.downloadConfig = strings.Clone(config.text[:config.routingStart])
	e.configAt = path
	return path, nil
}

// reload asks the running core to load the freshly written configuration.
func (e *Engine) reload(ctx context.Context, client *Client, path string, force bool, settings Settings) error {
	if err := client.ReplaceConfigs(ctx, path, force); err != nil {
		return err
	}
	if err := e.waitAPI(ctx, client); err != nil {
		return err
	}
	version, err := client.Version(ctx)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.version = version
	e.lastError = ""
	e.mu.Unlock()
	e.watchStreams(client)
	return e.selectGroups(ctx, client, settings)
}

// start launches the core process with the configuration and waits for it.
func (e *Engine) start(ctx context.Context, client *Client, path string, settings Settings) error {
	binary, err := ResolveBinary(settings.CoreBinary, e.store.Dir())
	if err != nil {
		return err
	}
	if err := e.launchCore(ctx, binary, path, settings); err != nil {
		return err
	}
	if err := e.waitAPI(ctx, client); err != nil {
		_ = e.stopCore()
		return err
	}
	version, err := client.Version(ctx)
	if err != nil {
		_ = e.stopCore()
		return err
	}
	e.mu.Lock()
	e.binary = binary
	e.version = version
	e.lastError = ""
	e.mu.Unlock()
	e.watchStreams(client)
	return e.selectGroups(ctx, client, settings)
}

func (e *Engine) setError(err error) {
	e.mu.Lock()
	if err == nil {
		e.lastError = ""
	} else {
		e.lastError = err.Error()
	}
	e.mu.Unlock()
	if err != nil {
		e.Log("error", "%v", err)
	}
}

// onOffText renders a switch state for the log.
func onOffText(enabled bool) string {
	if enabled {
		return "开启"
	}
	return "关闭"
}

// SetMode switches between global, rule and direct routing. Global mode routes
// through mihomo's GLOBAL selector rather than GCLASH, so its saved choice is
// restored before the patch: this keeps the two selectors independent and puts
// the new mode's node in effect as part of the same action.
func (e *Engine) SetMode(mode Mode) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	defer e.routingRevision.Add(1)
	client := e.Client()
	previous := e.store.SettingsSnapshot().Mode
	if err := e.store.SetMode(mode); err != nil {
		return err
	}
	e.Log("info", "切换代理模式：%s", mode)
	if mode == ModeGlobal {
		// PATCH /configs never rewrites a selector. Restore GLOBAL's own saved
		// member before taking effect, so global mode does not silently use the
		// rule-mode selector's last choice (mihomo's cachefile does that).
		if err := e.selectGroups(e.lifecycle, client, e.store.SettingsSnapshot()); err != nil {
			_ = e.store.SetMode(previous)
			return err
		}
	}
	if err := e.patch(map[string]any{"mode": string(mode)}); err != nil {
		// A rejected patch leaves the running tunnel in its old mode. Keep the
		// persisted setting in agreement instead of showing a mode that lied.
		_ = e.store.SetMode(previous)
		return err
	}
	return nil
}

// patch sends one hot configuration update to the running core.
func (e *Engine) patch(update map[string]any) error {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.PatchConfigs(ctx, update); err != nil {
		e.setError(err)
		return err
	}
	return nil
}

// Client reports the controller client of the running core.
func (e *Engine) Client() *Client {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.client
}

// ApplySettings stores and applies a full settings block. The new values are
// kept even when the core rejects them: the error is shown in the window and
// the user can correct the field, whereas silently reverting would throw away
// what was just typed (a core path, for example).
func (e *Engine) ApplySettings(settings Settings) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if err := e.store.SetSettings(settings); err != nil {
		return err
	}
	return e.apply()
}

type selectorChoice struct{ group, name string }

func (s *Settings) rememberChoice(group, name string) {
	if group == GroupName {
		s.Selected = name
		return
	}
	if s.GroupSelections == nil {
		s.GroupSelections = map[string]string{}
	}
	s.GroupSelections[group] = name
}

// SelectGroup commits the requested choice and any parent switch together.
// Both system proxy and TUN use the same rule-mode selection.
func (e *Engine) SelectGroup(group, name string) error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	defer e.routingRevision.Add(1)
	if group == "" {
		group = GroupName
	}
	previous := e.store.SettingsSnapshot()
	next := previous.clone()
	next.rememberChoice(group, name)
	changes := []selectorChoice{{group, name}}
	client := e.Client()
	var undo []selectorChoice
	rollback := func(cause error) error {
		ctx, cancel := context.WithTimeout(e.lifecycle, 3*time.Second)
		defer cancel()
		for _, old := range slices.Backward(undo) {
			cause = errors.Join(cause, client.Select(ctx, old.group, old.name))
		}
		return cause
	}
	if e.Enabled && client != nil && e.ProcessAlive() {
		ctx, cancel := context.WithTimeout(e.lifecycle, 8*time.Second)
		defer cancel()
		proxies, err := readySelectors(ctx, client, group)
		if err != nil {
			return err
		}
		if next.Mode == ModeRule && !next.DisableAutoFollow && group != GroupName && group != GlobalModeGroup {
			if parent := e.followParent(ctx, client, proxies, group); parent != "" {
				next.rememberChoice(parent, group)
				changes = append(changes, selectorChoice{parent, group})
			}
		}
		for _, target := range changes {
			proxy := proxies[target.group]
			if !slices.Contains(proxy.All, target.name) {
				return rollback(fmt.Errorf("分组 %s 中没有 %s", ProxyLabel(target.group), ProxyLabel(target.name)))
			}
			if proxy.Now == target.name {
				continue
			}
			if err := client.Select(ctx, target.group, target.name); err != nil {
				return rollback(err)
			}
			if proxy.Now != "" {
				undo = append(undo, selectorChoice{target.group, proxy.Now})
			}
		}
		confirmed, err := client.Proxies(ctx)
		if err != nil {
			return rollback(err)
		}
		for _, target := range changes {
			if confirmed[target.group].Now != target.name {
				return rollback(fmt.Errorf("内核未切换 %s 到 %s", ProxyLabel(target.group), ProxyLabel(target.name)))
			}
		}
	}
	save := func(settings Settings) error {
		return e.store.Update(func(state *State) error {
			state.Settings.Selected = settings.Selected
			state.Settings.GroupSelections = settings.GroupSelections
			return nil
		})
	}
	if err := save(next); err != nil {
		return errors.Join(rollback(err), save(previous))
	}
	if e.tunActive && len(undo) > 0 {
		e.closeOldTunConnections(client, undo)
	}
	return nil
}

// The controller can answer /version before it has published any groups.
func readySelectors(ctx context.Context, client *Client, required string) (map[string]CoreProxy, error) {
	for attempt := 0; ; attempt++ {
		proxies, err := client.Proxies(ctx)
		if err != nil || required == "" || len(proxies[required].All) > 0 {
			return proxies, err
		}
		if attempt == 20 {
			return nil, fmt.Errorf("内核未加载分组 %s", ProxyLabel(required))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// selectGroups restores each group's own choice. A stale member is skipped so
// a removed node never prevents the rest of the configuration from applying.
func (e *Engine) selectGroups(parent context.Context, client *Client, settings Settings) error {
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	required := ""
	if settings.Mode == ModeGlobal && settings.GroupSelections[GlobalModeGroup] != "" {
		required = GlobalModeGroup
	} else if settings.Selected != GroupName || len(settings.GroupSelections) > 0 {
		required = GroupName
	}
	proxies, err := readySelectors(ctx, client, required)
	if err != nil {
		return err
	}
	selections := make(map[string]string, len(settings.GroupSelections)+1)
	for group, name := range settings.GroupSelections {
		selections[group] = name
	}
	selections[GroupName] = settings.Selected
	var firstErr error
	for group, name := range selections {
		if name == "" || (group == GroupName && name == GroupName) {
			continue
		}
		selector, ok := proxies[group]
		if !ok {
			continue
		}
		if !slices.Contains(selector.All, name) {
			e.Log("warning", "分组 %s 的节点 %s 已不可用，保留当前选择", ProxyLabel(group), ProxyLabel(name))
			continue
		}
		if err := client.Select(ctx, group, name); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// GroupName reports the active proxy inside the GClash selector.
func (e *Engine) GroupName() string {
	client := e.Client()
	if client == nil || !e.ProcessAlive() {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	proxies, err := client.Proxies(ctx)
	if err != nil {
		return ""
	}
	group, ok := proxies[GroupName]
	if !ok {
		return ""
	}
	return group.Now
}

// ActiveGroups reports the live selection of every selector group.
func (e *Engine) ActiveGroups() map[string]string {
	selections := map[string]string{}
	for name, proxy := range e.activeSelectors() {
		if proxy.Now != "" {
			selections[name] = proxy.Now
		}
	}
	return selections
}

func (e *Engine) activeSelectors() map[string]CoreProxy {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	proxies, err := client.Proxies(ctx)
	if err != nil {
		return nil
	}
	for name, proxy := range proxies {
		if !strings.EqualFold(proxy.Type, "Selector") {
			delete(proxies, name)
			continue
		}
		proxy.Name = name
		proxies[name] = proxy
	}
	return proxies
}

// TestProxy measures one proxy with the configured URL and timeout.
func (e *Engine) TestProxy(name string) map[string]int {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() || strings.TrimSpace(name) == "" {
		return nil
	}
	settings := e.store.SettingsSnapshot()
	testURL := strings.TrimSpace(settings.TestURL)
	if testURL == "" {
		testURL = DefaultSettings().TestURL
	}
	timeout := time.Duration(settings.TestTimeout) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(DefaultSettings().TestTimeout) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout+time.Second)
	defer cancel()
	delay, err := client.Delay(ctx, name, testURL, timeout)
	if err != nil {
		return map[string]int{name: -1}
	}
	return map[string]int{name: delay}
}

// TestGroup measures all testable members of a proxy group concurrently.
func (e *Engine) TestGroup(group string) map[string]int {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	proxies, err := client.Proxies(ctx)
	cancel()
	if err != nil {
		return nil
	}
	selected, ok := proxies[group]
	if !ok {
		return nil
	}
	results := make(map[string]int)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, name := range selected.All {
		if proxy, exists := proxies[name]; !exists || !testableType(proxy.Type) {
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			result := e.TestProxy(name)
			mu.Lock()
			for proxy, delay := range result {
				results[proxy] = delay
			}
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	return results
}

// RestartCore restarts the child process using the latest generated config.
func (e *Engine) RestartCore() error {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if err := e.lifecycle.Err(); err != nil {
		return err
	}
	if !e.Enabled {
		return errors.New("内核已禁用")
	}
	if err := e.stopCore(); err != nil {
		return err
	}
	e.Log("info", "正在重启 mihomo 内核")
	return e.apply()
}

// CoreRuleProviders reports the rule providers the running core manages.
func (e *Engine) CoreRuleProviders() map[string]RuleProvider {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	providers, err := client.RuleProviders(ctx)
	if err != nil {
		return nil
	}
	return providers
}

// QueryDNS resolves a hostname using the core's DNS configuration.
func (e *Engine) QueryDNS(name, kind string) ([]DNSAnswer, error) {
	client := e.Client()
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("请输入要查询的域名")
	}
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return nil, errors.New("内核未运行，无法查询 DNS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return client.QueryDNS(ctx, name, kind)
}

// UpdateGeoData refreshes the core's geographic databases.
func (e *Engine) UpdateGeoData() error {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return errors.New("内核未运行，无法更新 Geo 数据")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := client.UpdateGeoData(ctx); err != nil {
		return err
	}
	e.Log("info", "Geo 数据更新完成")
	return nil
}

// TestAll measures latency for every node through the core API concurrently.
func (e *Engine) TestAll() map[string]int {
	return e.TestNodeDelays(nil)
}

// TestNodeDelays measures the named nodes, or all nodes when names is nil.
func (e *Engine) TestNodeDelays(names []string) map[string]int {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil
	}
	settings := e.store.SettingsSnapshot()
	testURL := strings.TrimSpace(settings.TestURL)
	if testURL == "" {
		testURL = DefaultSettings().TestURL
	}
	timeout := time.Duration(settings.TestTimeout) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(DefaultSettings().TestTimeout) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	proxies, err := client.Proxies(ctx)
	if err != nil {
		e.setError(err)
		return nil
	}
	if names != nil {
		requested := make(map[string]CoreProxy, len(names))
		for _, name := range names {
			requested[name] = proxies[name]
		}
		proxies = requested
	}
	results := make(map[string]int, len(proxies))
	var mu sync.Mutex
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, 8)
	for name, proxy := range proxies {
		if !testableType(proxy.Type) {
			continue
		}
		wg.Add(1)
		semaphore <- struct{}{}
		go func(name string) {
			defer wg.Done()
			defer func() { <-semaphore }()
			attempt, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			delay, err := client.Delay(attempt, name, testURL, timeout)
			mu.Lock()
			if err != nil {
				results[name] = -1
			} else {
				results[name] = delay
			}
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	return results
}

// testableType filters out groups and built-in outbounds.
func testableType(kind string) bool {
	switch strings.ToLower(kind) {
	case "direct", "reject", "rejectdrop", "compatible", "pass", "passrule",
		"selector", "urltest", "fallback", "loadbalance", "relay":
		return false
	}
	return kind != ""
}

// watchStreams starts zashboard's four core subscriptions together: traffic,
// memory, logs and connections. Until all streams are up, RefreshStats keeps
// the legacy REST snapshots as a fallback.
func (e *Engine) watchStreams(client *Client) {
	e.stopStreams()
	e.seedLogs()
	level := e.store.SettingsSnapshot().LogLevel
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.mu.Lock()
	e.streamCancel = cancel
	e.streamsDone = done
	e.mu.Unlock()
	var wg sync.WaitGroup
	start := func(name string, run func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := run(ctx); err != nil && ctx.Err() == nil {
				e.Log("warn", "内核 %s 流中断：%v", name, err)
				e.mu.Lock()
				switch name {
				case "memory":
					e.memoryStream = false
				case "traffic":
					e.trafficStream = false
				case "connections":
					e.connectionStream = false
				}
				e.mu.Unlock()
			}
		}()
	}
	start("traffic", func(ctx context.Context) error {
		return client.Traffic(ctx, func(value TrafficValue) {
			e.applyTrafficSample(value)
		})
	})
	start("memory", func(ctx context.Context) error {
		return client.MemoryStream(ctx, func(value MemoryValue) {
			e.mu.Lock()
			e.memoryStream = true
			e.status.Memory = value.Inuse
			e.status.MemoryHistory = append(e.status.MemoryHistory, HistorySample{At: time.Now(), Up: int64(value.Inuse)})
			e.status.MemoryHistory = trimHistory(e.status.MemoryHistory)
			e.memoryStream = true
			e.mu.Unlock()
		})
	})
	start("logs", func(ctx context.Context) error {
		return client.LogStream(ctx, level, func(level, message string) {
			e.logs.AddCore(level, message)
		})
	})
	start("connections", func(ctx context.Context) error {
		return client.ConnectionStream(ctx, func(value CoreStats) {
			e.applyConnections(value)
		})
	})
	go func() {
		wg.Wait()
		close(done)
	}()
}

// applyTrafficSample records one core-published per-second blip and the totals.
func (e *Engine) applyTrafficSample(value TrafficValue) {
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.trafficStream = true
	e.appendRateSample(HistorySample{At: now, Up: value.Up, Down: value.Down})
	e.status.UploadRate = value.Up
	e.status.DownloadRate = value.Down
	e.status.UploadTotal = value.UpTotal
	e.status.DownloadTotal = value.DownTotal
}

// applyConnections merges one /connections snapshot into the traffic recorder.
func (e *Engine) applyConnections(value CoreStats) {
	now := time.Now()
	e.traffic.Update(now, value.Connections)
	e.mu.Lock()
	e.connectionStream = true
	e.status.Connections = len(value.Connections)
	e.status.UploadTotal = value.UploadTotal
	e.status.DownloadTotal = value.DownloadTotal
	e.status.ConnectionsHistory = append(e.status.ConnectionsHistory, HistorySample{At: now, Up: int64(len(value.Connections))})
	e.status.ConnectionsHistory = trimHistory(e.status.ConnectionsHistory)
	e.mu.Unlock()
}

// seedLogs copies what the core already wrote to mihomo.log into the store.
// The startup lines are emitted before the log stream can be subscribed, so
// without this the view would open on an empty core log.
func (e *Engine) seedLogs() {
	if e.logs == nil {
		return
	}
	entries, err := e.logs.CoreTail(logCapacity)
	if err != nil || len(entries) == 0 {
		return
	}
	for _, entry := range entries {
		when, level, message := parseCoreLogLine(entry.Message)
		e.logs.addCoreAt(when, level, message)
	}
}

// parseCoreLogLine extracts the timestamp, level and message from a mihomo log
// line such as `time="2026-10-27T16:44:26.1+08:00" level=info msg="..."`.
func parseCoreLogLine(line string) (time.Time, string, string) {
	var when time.Time
	level := ""
	message := line
	for _, field := range strings.Fields(line) {
		if value, ok := strings.CutPrefix(field, `time="`); ok {
			stamp := strings.TrimSuffix(value, `"`)
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000000000Z07:00"} {
				if parsed, err := time.Parse(layout, stamp); err == nil {
					when = parsed
					break
				}
			}
		}
		if value, ok := strings.CutPrefix(field, "level="); ok {
			level = strings.Trim(value, `"`)
		}
	}
	// msg is quoted and may itself contain quotes, so the scan stops at the
	// closing quote that precedes the next ` key="` pair.
	if index := strings.Index(line, `msg="`); index >= 0 {
		rest := line[index+5:]
		if end := strings.Index(rest, `" `); end >= 0 {
			message = rest[:end]
		} else {
			message = strings.TrimSuffix(rest, `"`)
		}
	}
	return when, level, message
}

// streamsActive reports whether zashboard's three live metric streams are all
// connected; a missing one re-enables that metric's REST fallback.
func (e *Engine) streamsActive() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.trafficStream && e.connectionStream && e.memoryStream
}

// stopStreams ends all four core subscriptions. The WaitGroup channel keeps a
// restart from racing with callbacks of the old core process.
func (e *Engine) stopStreams() {
	e.mu.Lock()
	cancel, done := e.streamCancel, e.streamsDone
	e.streamCancel = nil
	e.streamsDone = nil
	e.trafficStream = false
	e.connectionStream = false
	e.memoryStream = false
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// RefreshStats is the REST fallback for cores that do not accept the four
// WebSocket subscriptions. It never duplicates a /traffic blip in the chart;
// when those streams are live they are the source of zashboard's history.
func (e *Engine) RefreshStats() {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		e.mu.Lock()
		e.status.at = time.Time{}
		e.mu.Unlock()
		e.traffic.Update(time.Now(), nil)
		return
	}
	if !e.statsMu.TryLock() {
		return
	}
	defer e.statsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	config, err := client.Configs(ctx)
	if err != nil {
		return
	}
	// /connections can be several MiB. Don't request a second copy while
	// the streams supply the counters and the complete connection list.
	if e.streamsActive() {
		e.mu.Lock()
		e.status.Mode = Mode(config.Mode)
		// Keep a baseline in case the traffic stream drops before the next tick.
		e.status.at = time.Now()
		e.status.lastUpload = e.status.UploadTotal
		e.status.lastDownload = e.status.DownloadTotal
		e.mu.Unlock()
		return
	}
	stats, err := client.Stats(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	e.mu.RLock()
	previous := e.status
	streamTotals := e.trafficStream
	streamConnections := e.connectionStream
	streamMemory := e.memoryStream
	e.mu.RUnlock()
	if !streamConnections {
		e.traffic.Update(now, stats.Connections)
	}
	e.mu.Lock()
	e.status.Mode = Mode(config.Mode)
	e.status.at = now
	e.status.lastUpload = stats.UploadTotal
	e.status.lastDownload = stats.DownloadTotal
	if !streamTotals || !streamConnections {
		e.status.UploadTotal = stats.UploadTotal
		e.status.DownloadTotal = stats.DownloadTotal
		e.status.Connections = len(stats.Connections)
	}
	if !streamTotals {
		rate := func(current, last int64) int64 {
			if previous.at.IsZero() {
				return 0
			}
			elapsed := now.Sub(previous.at).Seconds()
			if elapsed <= 0 {
				return 0
			}
			if delta := current - last; delta > 0 {
				return int64(float64(delta) / elapsed)
			}
			return 0
		}
		up := rate(stats.UploadTotal, previous.lastUpload)
		down := rate(stats.DownloadTotal, previous.lastDownload)
		e.appendRateSample(HistorySample{At: now, Up: up, Down: down})
		e.status.UploadRate = up
		e.status.DownloadRate = down
	}
	if !streamMemory {
		e.status.MemoryHistory = append(e.status.MemoryHistory, HistorySample{At: now, Up: int64(e.status.Memory)})
		e.status.MemoryHistory = trimHistory(e.status.MemoryHistory)
	}
	if !streamConnections {
		e.status.ConnectionsHistory = append(e.status.ConnectionsHistory, HistorySample{At: now, Up: int64(len(stats.Connections))})
		e.status.ConnectionsHistory = trimHistory(e.status.ConnectionsHistory)
	}
	e.mu.Unlock()
	e.refreshMemoryFallback()
}

// refreshMemoryFallback reads the resident size of the core process when the
// memory stream is not available.
func (e *Engine) refreshMemoryFallback() {
	e.mu.RLock()
	streaming := e.memoryStream
	proc := e.proc
	e.mu.RUnlock()
	if streaming || proc == nil || proc.command.Process == nil {
		return
	}
	size, err := processResidentMemory(proc.command.Process.Pid)
	if err != nil || size == 0 {
		return
	}
	e.mu.Lock()
	e.status.Memory = size
	e.mu.Unlock()
}

// Traffic returns the recorded connections plus live rates for the traffic
// page. Recording can be switched off in the settings; while it is off the
// snapshot carries nothing but the totals.
func (e *Engine) Traffic() TrafficStats {
	stats, _ := e.TrafficInto(nil)
	return stats
}

// TrafficInto reuses the caller's previous snapshot. The returned records
// contain Active followed by History, and both views share that storage.
func (e *Engine) TrafficInto(dst []ConnectionRecord) (TrafficStats, []ConnectionRecord) {
	e.mu.RLock()
	// Both the connection stream and the REST fallback populate these counters
	// in the background. Reading the traffic page must never wait on the core.
	up, down := e.status.UploadRate, e.status.DownloadRate
	stats := CoreStats{UploadTotal: e.status.UploadTotal, DownloadTotal: e.status.DownloadTotal}
	e.mu.RUnlock()
	return e.traffic.snapshotInto(dst, stats, up, down)
}

// SetExtraRules stores the hand-written rules from the rules page and applies
// them to the running core.
func (e *Engine) SetExtraRules(rules []string) error {
	if err := e.store.Update(func(state *State) error {
		state.Settings.ExtraRules = rules
		return nil
	}); err != nil {
		return err
	}
	e.Log("info", "新增规则已保存：%d 条", len(rules))
	return e.Apply()
}

// CoreRules reads the rule table the running core has loaded. It is empty when
// the core is unavailable, so the rules page can still show the other sections.
func (e *Engine) CoreRules() []CoreRule {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	rules, err := client.Rules(ctx)
	if err != nil {
		return nil
	}
	return rules
}

// TrafficEnabled reports whether connection recording is on.
func (e *Engine) TrafficEnabled() bool { return e.traffic.Enabled() }

// SetTrafficEnabled toggles recording and persists the choice.
func (e *Engine) SetTrafficEnabled(on bool) error {
	if err := e.store.Update(func(state *State) error {
		state.Settings.RecordTraffic = on
		return nil
	}); err != nil {
		return err
	}
	e.traffic.SetEnabled(on)
	e.Log("info", "网络记录：%s", onOffText(on))
	return nil
}

// CloseConnection terminates one live proxied connection.
func (e *Engine) CloseConnection(id string) error {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return errors.New("内核未运行，无法关闭连接")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.CloseConnection(ctx, id); err != nil {
		return err
	}
	e.Log("info", "已关闭连接：%s", id)
	return nil
}

// CloseAllConnections terminates every live proxied connection.
func (e *Engine) CloseAllConnections() error {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return errors.New("内核未运行，无法关闭连接")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.CloseAllConnections(ctx); err != nil {
		return err
	}
	e.Log("info", "已关闭全部网络连接")
	return nil
}

// FlushDNSCache clears the core's DNS and fake-ip caches.
func (e *Engine) FlushDNSCache() error {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return errors.New("内核未运行，无法清理缓存")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.FlushDNSCache(ctx); err != nil {
		return err
	}
	if err := client.FlushFakeIP(ctx); err != nil {
		return err
	}
	e.Log("info", "已清理 DNS 与 Fake-IP 缓存")
	return nil
}

// ClearTrafficHistory drops the recorded history and the rolling rate curve,
// so the next chart starts from the first sample after the clear action.
func (e *Engine) ClearTrafficHistory() {
	e.traffic.ClearHistory()
	e.mu.Lock()
	e.history = nil
	e.mu.Unlock()
	e.Log("info", "已清空网络历史记录")
}

// Snapshot reports the live status for the UI.
func (e *Engine) Snapshot() Status {
	alive := e.ProcessAlive()
	now := time.Now()
	e.mu.RLock()
	status := Status{
		Running:            alive,
		Error:              e.lastError,
		Version:            e.version,
		Binary:             e.binary,
		UploadRate:         e.status.UploadRate,
		DownloadRate:       e.status.DownloadRate,
		UploadTotal:        e.status.UploadTotal,
		DownloadTotal:      e.status.DownloadTotal,
		Connections:        e.status.Connections,
		Memory:             e.status.Memory,
		Mode:               e.status.Mode,
		SystemProxy:        e.proxy.enabled(),
		Tun:                alive && e.tunActive,
		History:            rateHistory(e.history, now),
		MemoryHistory:      rateHistory(e.status.MemoryHistory, now),
		ConnectionsHistory: rateHistory(e.status.ConnectionsHistory, now),
	}
	e.mu.RUnlock()
	if alive {
		status.Error = ""
	}
	mode, port, tun := e.store.statusSettings()
	if status.Mode == "" {
		status.Mode = mode
	}
	if !e.Enabled {
		status.Tun = tun
	}
	status.MixedPort = port
	return status
}

// Shutdown detaches the desktop from the listener, stops the core and closes the GUI log.
func (e *Engine) Shutdown() error {
	// Cancel an in-flight Apply before waiting for it to release the lifecycle lock.
	e.cancelLifecycle()
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	return errors.Join(e.stopCore(), e.logs.Close())
}
