package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// GroupName is the selector group GClash creates for the node list shown in
// the UI. GlobalModeGroup is mihomo's own selector, which decides the outbound
// while the tunnel runs in global mode.
const (
	GroupName       = "GCLASH"
	GlobalModeGroup = "GLOBAL"
)

// Engine starts and controls the mihomo process. The GUI never links the core:
// configuration is written to a YAML file, mihomo is spawned as a child
// process, and every runtime operation goes through its RESTful API.
type Engine struct {
	mu        sync.RWMutex
	store     *Store
	config    string
	configAt  string
	binary    string
	logPath   string
	proc      *process
	version   string
	lastError string
	proxy     *sysProxyState
	client    *Client
	status    CoreStatus
	install   *Installer
	// memoryCancel stops the /memory subscription of the running core.
	memoryCancel context.CancelFunc
	memoryStream bool
	// logCancel stops the /logs subscription of the running core.
	logCancel context.CancelFunc
	logs      *LogStore
	statsMu   sync.Mutex
	traffic   *TrafficStore

	// Enabled is false when GCLASH_NO_CORE is set. The UI then exercises the
	// store without starting the process, which keeps headless tests hermetic.
	Enabled bool
}

// CoreStatus caches the counters the overview renders, refreshed in the
// background so rendering never waits for the controller.
type CoreStatus struct {
	UploadRate    int64
	DownloadRate  int64
	UploadTotal   int64
	DownloadTotal int64
	Connections   int
	Memory        uint64
	Mode          Mode
	at            time.Time
	lastUpload    int64
	lastDownload  int64
}

// Status is the snapshot the UI renders.
type Status struct {
	Running       bool
	Mode          Mode
	SystemProxy   bool
	Tun           bool
	MixedPort     int
	UploadRate    int64
	DownloadRate  int64
	UploadTotal   int64
	DownloadTotal int64
	Connections   int
	Memory        uint64
	Version       string
	Binary        string
	Error         string
}

// NewEngine binds an engine to the given store.
func NewEngine(store *Store) *Engine {
	engine := &Engine{
		store:   store,
		proxy:   newSysProxyState(store.Path()),
		Enabled: os.Getenv("GCLASH_NO_CORE") == "",
	}
	engine.install = NewInstaller(store.Dir())
	engine.logs = NewLogStore(store.Dir())
	engine.traffic = NewTrafficStore()
	engine.traffic.SetEnabled(store.Snapshot().Settings.RecordTraffic)
	engine.proxy.sync(store)
	if engine.Enabled {
		engine.ReapStale()
	}
	return engine
}

// Config renders the currently active YAML configuration.
func (e *Engine) Config() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.config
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
	_, err := ResolveBinary(e.store.Snapshot().Settings.CoreBinary, e.store.Dir())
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
	binary, err := ResolveBinary(e.store.Snapshot().Settings.CoreBinary, e.store.Dir())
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
	writef("profile:")
	writef("  store-selected: true")
	writef("  store-fake-ip: true")
	writef("dns:")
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
	writef("tun:")
	writef("  enable: %t", settings.Tun)
	writef("  stack: mixed")
	writef("  device: gclash-tun")
	writef("  auto-route: true")
	writef("  auto-detect-interface: true")
	writef("  dns-hijack:")
	writef("    - any:53")

	nodes := usableNodes(state.Nodes)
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
		proxies := make([]*yaml.Node, 0, len(nodes))
		for _, node := range nodes {
			proxies = append(proxies, proxyYAML(node, names))
		}
		encoded, err := yaml.Marshal(proxies)
		if err != nil {
			return "", fmt.Errorf("gclash: encode proxies: %w", err)
		}
		writef("proxies:")
		for _, line := range strings.Split(strings.TrimRight(string(encoded), "\n"), "\n") {
			writef("  %s", line)
		}
	}
	writef("proxy-groups:")
	for _, line := range groupLines(groups) {
		writef("%s", line)
	}
	writef("  - name: %s", GroupName)
	writef("    type: select")
	writef("    proxies:")
	if len(nodes) == 0 {
		writef("      - DIRECT")
	} else {
		for _, node := range nodes {
			writef("      - %s", quoteIfNeeded(node.Name))
		}
		for _, group := range groups {
			writef("      - %s", quoteIfNeeded(group.Name))
		}
	}
	writeRuleProviders(&builder, state)
	writef("rules:")
	for _, rule := range rulesForState(state) {
		writef("  - %s", rule)
	}
	return builder.String(), nil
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

// proxyYAML encodes one proxy mapping with name and type first, so the
// generated document stays readable when a node carries many options.
func proxyYAML(node Node, names map[string]bool) *yaml.Node {
	mapping := &yaml.Node{Kind: yaml.MappingNode}
	add := func(key string, value any) {
		if value == nil || key == "name" {
			return
		}
		// A dialer-proxy that points at a node or group we did not keep would
		// make mihomo abort, so the option is dropped instead.
		if key == "dialer-proxy" {
			if text, ok := value.(string); ok && !names[text] {
				return
			}
		}
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
		valueNode := &yaml.Node{Kind: yaml.ScalarNode}
		if err := valueNode.Encode(value); err != nil {
			valueNode.SetString(fmt.Sprint(value))
		}
		mapping.Content = append(mapping.Content, keyNode, valueNode)
	}
	server := node.Server
	if configured, ok := node.Config["server"].(string); ok && configured != "" {
		server = configured
	}
	port := node.Port
	if configured := intValue(node.Config["port"]); configured > 0 {
		port = configured
	}
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "name"},
		&yaml.Node{Kind: yaml.ScalarNode, Value: node.Name},
		&yaml.Node{Kind: yaml.ScalarNode, Value: "type"},
		&yaml.Node{Kind: yaml.ScalarNode, Value: node.Type},
		&yaml.Node{Kind: yaml.ScalarNode, Value: "server"},
		&yaml.Node{Kind: yaml.ScalarNode, Value: server},
		&yaml.Node{Kind: yaml.ScalarNode, Value: "port"},
		&yaml.Node{Kind: yaml.ScalarNode, Value: strconv.Itoa(port)},
	)
	// name/type/server/port are written above, so a copy from the subscription
	// would produce a duplicate mapping key and mihomo refuses to load it.
	keys := make([]string, 0, len(node.Config))
	for key := range node.Config {
		switch key {
		case "name", "type", "server", "port":
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		add(key, node.Config[key])
	}
	return mapping
}

func quoteIfNeeded(name string) string {
	if strings.ContainsAny(name, ":,{}[]#&*!|>'\"%@`") || strings.TrimSpace(name) != name {
		return strconv.Quote(name)
	}
	return name
}

func usableNodes(nodes []Node) []Node {
	out := make([]Node, 0, len(nodes))
	for _, node := range nodes {
		if node.Type == "" || node.Server == "" {
			continue
		}
		out = append(out, node)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// clientFor builds a controller client from the current settings.
func (e *Engine) clientFor(settings Settings) (*Client, error) {
	return NewClient(settings.Controller, settings.Secret)
}

// Apply writes the configuration and (re)starts the core so the store state
// reaches it. When the process already runs the configuration is reloaded
// through the API instead of a restart, which keeps connections alive.
func (e *Engine) Apply() error {
	settings := e.store.Snapshot().Settings
	client, err := e.clientFor(settings)
	if err != nil {
		e.setError(err)
		return err
	}
	e.mu.Lock()
	e.client = client
	e.mu.Unlock()
	// The settings page can toggle recording at any time; Apply is what every
	// settings change funnels through, so the recorder tracks the store here.
	e.traffic.SetEnabled(settings.RecordTraffic)
	path, err := e.writeConfig()
	if err != nil {
		e.setError(err)
		return err
	}
	if !e.Enabled {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	e.Log("info", "应用配置：%s，模式 %s，混合端口 %d", path, settings.Mode, settings.MixedPort)
	if e.ProcessAlive() {
		if err := e.reload(ctx, client, path); err == nil {
			return e.applySystemProxy(settings.SystemProxy, settings.MixedPort)
		}
		// A hot reload can be rejected by a core that lost its state; fall
		// back to a clean restart rather than leaving a half applied config.
		_ = e.stopCore()
	}
	if err := e.start(ctx, client, path); err != nil {
		e.setError(err)
		return err
	}
	e.Log("info", "内核已启动：%s（%s）", e.binary, e.version)
	return e.applySystemProxy(settings.SystemProxy, settings.MixedPort)
}

// writeConfig renders the configuration into the core home directory. The
// path has to live under that directory because the API refuses to load files
// from anywhere else.
func (e *Engine) writeConfig() (string, error) {
	state := e.store.Snapshot()
	config, err := BuildConfig(state)
	if err != nil {
		return "", err
	}
	path := filepath.Join(e.store.Dir(), "config.yaml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		return "", err
	}
	e.mu.Lock()
	e.config, e.configAt = config, path
	e.mu.Unlock()
	return path, nil
}

// reload asks the running core to load the freshly written configuration.
func (e *Engine) reload(ctx context.Context, client *Client, path string) error {
	if err := client.ReplaceConfigs(ctx, path); err != nil {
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
	e.watchMemory(client)
	e.watchLogs(client)
	return e.selectGroups(client)
}

// start launches the core process with the configuration and waits for it.
func (e *Engine) start(ctx context.Context, client *Client, path string) error {
	binary, err := ResolveBinary(e.store.Snapshot().Settings.CoreBinary, e.store.Dir())
	if err != nil {
		return err
	}
	if err := e.startCore(binary, path); err != nil {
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
	e.watchMemory(client)
	e.watchLogs(client)
	return e.selectGroups(client)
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

// SetMode switches between global, rule and direct routing.
func (e *Engine) SetMode(mode Mode) error {
	if err := e.store.SetMode(mode); err != nil {
		return err
	}
	e.Log("info", "切换代理模式：%s", mode)
	return e.patch(map[string]any{"mode": string(mode)})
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

// SetSystemProxy toggles the operating system proxy.
func (e *Engine) SetSystemProxy(enabled bool) error {
	state := e.store.Snapshot()
	settings := state.Settings
	settings.SystemProxy = enabled
	if err := e.store.SetSettings(settings); err != nil {
		return err
	}
	e.Log("info", "系统代理：%s", onOffText(enabled))
	if !e.Enabled {
		e.proxy.mark(enabled)
		return nil
	}
	return e.applySystemProxy(enabled, settings.MixedPort)
}

// SetTun toggles the TUN inbound. The core can only create the device when it
// has the privileges, so a rejected device is reported instead of leaving a
// switch that lies.
func (e *Engine) SetTun(enabled bool) error {
	state := e.store.Snapshot()
	settings := state.Settings
	settings.Tun = enabled
	if err := e.store.SetSettings(settings); err != nil {
		return err
	}
	e.Log("info", "TUN：%s", onOffText(enabled))
	if !e.Enabled {
		return nil
	}
	client := e.Client()
	if client == nil || !e.ProcessAlive() {
		return errors.New("内核未运行，无法切换 TUN")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	patch := map[string]any{"tun": map[string]any{"enable": enabled}}
	if err := client.PatchConfigs(ctx, patch); err != nil {
		settings.Tun = !enabled
		_ = e.store.SetSettings(settings)
		e.setError(err)
		return fmt.Errorf("切换 TUN 失败（需要管理员权限）：%w", err)
	}
	config, err := client.Configs(ctx)
	if err != nil {
		return err
	}
	if config.Tun.Enable != enabled {
		settings.Tun = config.Tun.Enable
		_ = e.store.SetSettings(settings)
		if enabled {
			return errors.New("内核未能创建 TUN 设备，请以管理员权限运行内核")
		}
		return errors.New("内核未能关闭 TUN 设备")
	}
	return nil
}

// ApplySettings stores and applies a full settings block. The new values are
// kept even when the core rejects them: the error is shown in the window and
// the user can correct the field, whereas silently reverting would throw away
// what was just typed (a core path, for example).
func (e *Engine) ApplySettings(settings Settings) error {
	if err := e.store.SetSettings(settings); err != nil {
		return err
	}
	return e.Apply()
}

// SelectGroup switches the active proxy in one selector. An empty group keeps
// the legacy default-selector behavior; named groups are independent.
func (e *Engine) SelectGroup(group, name string) error {
	if group == "" {
		group = GroupName
	}
	if err := e.store.Update(func(state *State) error {
		if group == GroupName {
			state.Settings.Selected = name
			return nil
		}
		if state.Settings.GroupSelections == nil {
			state.Settings.GroupSelections = map[string]string{}
		}
		state.Settings.GroupSelections[group] = name
		return nil
	}); err != nil {
		return err
	}
	if !e.Enabled || e.Client() == nil || !e.ProcessAlive() {
		return nil
	}
	return e.selectGroups(e.Client())
}

// selectGroups restores each group's own choice. A stale member is skipped so
// a removed node never prevents the rest of the configuration from applying.
func (e *Engine) selectGroups(client *Client) error {
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	proxies, err := client.Proxies(ctx)
	if err != nil {
		return err
	}
	settings := e.store.Snapshot().Settings
	selections := make(map[string]string, len(settings.GroupSelections)+1)
	for group, name := range settings.GroupSelections {
		selections[group] = name
	}
	selections[GroupName] = settings.Selected
	var firstErr error
	for group, name := range selections {
		if name == "" || name == GroupName {
			continue
		}
		selector, ok := proxies[group]
		if !ok {
			continue
		}
		member := false
		for _, candidate := range selector.All {
			if candidate == name {
				member = true
				break
			}
		}
		if !member {
			e.Log("warning", "分组 %s 的节点 %s 已不可用，保留当前选择", group, name)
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
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return selections
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	proxies, err := client.Proxies(ctx)
	if err != nil {
		return selections
	}
	for name, proxy := range proxies {
		if strings.EqualFold(proxy.Type, "Selector") && proxy.Now != "" {
			selections[name] = proxy.Now
		}
	}
	return selections
}

// TestAll measures latency for every node through the core API concurrently.
func (e *Engine) TestAll() map[string]int {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		return nil
	}
	settings := e.store.Snapshot().Settings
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

// watchMemory subscribes to the core memory stream. The figure is the RSS of
// the mihomo process, which is what the overview reports; /connections carries
// the same field but never updates it, so a subscription is the only way to
// read it.
func (e *Engine) watchMemory(client *Client) {
	e.mu.Lock()
	if e.memoryCancel != nil {
		e.memoryCancel()
		e.memoryCancel = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.memoryCancel = cancel
	e.memoryStream = true
	e.mu.Unlock()
	go func() {
		err := client.Memory(ctx, func(value MemoryValue) {
			e.mu.Lock()
			e.status.Memory = value.Inuse
			e.mu.Unlock()
		})
		e.mu.Lock()
		if ctx.Err() == nil && err != nil {
			// The stream broke while the core still runs: fall back to the
			// process table on the next refresh instead of showing a stale 0.
			e.memoryStream = false
		}
		e.mu.Unlock()
	}()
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

// watchLogs subscribes to the core log stream and mirrors it into the store.
func (e *Engine) watchLogs(client *Client) {
	e.stopLogWatch()
	e.seedLogs()
	level := e.store.Snapshot().Settings.LogLevel
	ctx, cancel := context.WithCancel(context.Background())
	e.mu.Lock()
	e.logCancel = cancel
	e.mu.Unlock()
	go func() {
		err := client.Logs(ctx, level, func(level, message string) {
			e.logs.AddCore(level, message)
		})
		if err != nil && ctx.Err() == nil {
			e.Log("warn", "内核日志流中断：%v", err)
		}
	}()
}

// stopLogWatch ends the log subscription.
func (e *Engine) stopLogWatch() {
	e.mu.Lock()
	cancel := e.logCancel
	e.logCancel = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// stopMemoryWatch ends the subscription.
func (e *Engine) stopMemoryWatch() {
	e.mu.Lock()
	if e.memoryCancel != nil {
		e.memoryCancel()
		e.memoryCancel = nil
	}
	e.memoryStream = false
	e.mu.Unlock()
}

// RefreshStats pulls the counters from the core API in the background. It runs in the background
// and leaves the last known values in place when the core is unreachable.
func (e *Engine) RefreshStats() {
	client := e.Client()
	if !e.Enabled || client == nil || !e.ProcessAlive() {
		e.mu.Lock()
		e.status.at = time.Time{}
		e.mu.Unlock()
		e.traffic.Update(time.Now(), nil)
		return
	}
	// Only one stats request may be in flight; the render loop asks again on
	// the next tick anyway.
	if !e.statsMu.TryLock() {
		return
	}
	defer e.statsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	stats, err := client.Stats(ctx)
	if err != nil {
		return
	}
	config, err := client.Configs(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	e.mu.Lock()
	previous := e.status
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
	e.traffic.Update(now, stats.Connections)
	e.status = CoreStatus{
		UploadRate:    rate(stats.UploadTotal, previous.lastUpload),
		DownloadRate:  rate(stats.DownloadTotal, previous.lastDownload),
		UploadTotal:   stats.UploadTotal,
		DownloadTotal: stats.DownloadTotal,
		Connections:   len(stats.Connections),
		Mode:          Mode(config.Mode),
		at:            now,
		lastUpload:    stats.UploadTotal,
		lastDownload:  stats.DownloadTotal,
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
	e.mu.RLock()
	up, down := e.status.UploadRate, e.status.DownloadRate
	e.mu.RUnlock()
	stats := CoreStats{}
	if client := e.Client(); client != nil && e.Enabled && e.ProcessAlive() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if answer, err := client.Stats(ctx); err == nil {
			stats = answer
		}
	}
	return e.traffic.Snapshot(stats, up, down)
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

// ClearTrafficHistory drops the recorded history.
func (e *Engine) ClearTrafficHistory() {
	e.traffic.ClearHistory()
	e.Log("info", "已清空网络历史记录")
}

// Snapshot reports the live status for the UI.
func (e *Engine) Snapshot() Status {
	alive := e.ProcessAlive()
	e.mu.RLock()
	status := Status{
		Running:       alive,
		Error:         e.lastError,
		Version:       e.version,
		Binary:        e.binary,
		UploadRate:    e.status.UploadRate,
		DownloadRate:  e.status.DownloadRate,
		UploadTotal:   e.status.UploadTotal,
		DownloadTotal: e.status.DownloadTotal,
		Connections:   e.status.Connections,
		Memory:        e.status.Memory,
		Mode:          e.status.Mode,
		SystemProxy:   e.proxy.enabled(),
	}
	e.mu.RUnlock()
	if alive {
		status.Error = ""
	}
	settings := e.store.Snapshot().Settings
	if status.Mode == "" {
		status.Mode = settings.Mode
	}
	status.Tun = settings.Tun
	status.MixedPort = settings.MixedPort
	return status
}

// Shutdown stops the core and reverts system side effects.
func (e *Engine) Shutdown() error {
	e.stopMemoryWatch()
	e.stopLogWatch()
	proxyErr := e.applySystemProxy(false, 0)
	stopErr := e.stopCore()
	if stopErr != nil {
		return stopErr
	}
	return proxyErr
}
