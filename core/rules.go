package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// ParseRules accepts the formats commonly published for Clash and mihomo:
// a rules/payload YAML sequence, a - rule list, or one rule per line. For a
// non-MATCH rule without an outbound the default is GCLASH; PROXY also maps to
// GCLASH's selector so a public list works with the nodes managed by this
// application.
func ParseRules(body []byte) ([]string, error) {
	var document struct {
		Rules   []string `yaml:"rules"`
		Payload []string `yaml:"payload"`
	}
	var entries []string
	// Without a mapping separator this can only be a line list. Avoid
	// decoding it as one giant YAML scalar before splitting it anyway.
	if bytes.IndexByte(body, ':') >= 0 && yaml.Unmarshal(body, &document) == nil {
		switch {
		case len(document.Rules) > 0:
			entries = document.Rules
		case len(document.Payload) > 0:
			entries = document.Payload
		}
	}
	if len(entries) == 0 {
		entries = strings.Split(string(body), "\n")
	}
	return normalizeRules(entries)
}

// normalizeRules consumes the decoded list and compacts it in place.
func normalizeRules(entries []string) ([]string, error) {
	rules := entries[:0]
	for index, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" || strings.HasPrefix(entry, "#") || strings.HasPrefix(entry, "//") {
			continue
		}
		entry = strings.TrimSpace(strings.TrimPrefix(entry, "- "))
		rule, err := normalizeRule(entry)
		if err != nil {
			return nil, fmt.Errorf("gclash: rule %d: %w", index+1, err)
		}
		rules = append(rules, rule)
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("gclash: rule document contains no rules")
	}
	clear(entries[len(rules):])
	return rules, nil
}

func normalizeRule(rule string) (string, error) {
	first, _, _ := strings.Cut(rule, ",")
	kind := strings.ToUpper(strings.TrimSpace(first))
	var fields [4]string
	parts := fields[:0]
	switch kind {
	case "AND", "OR", "NOT", "SUB-RULE":
		parts = splitLogicalRule(rule)
	default:
		for field := range strings.SplitSeq(rule, ",") {
			parts = append(parts, field)
		}
	}
	if len(parts) < 2 {
		return "", fmt.Errorf("invalid rule %q", rule)
	}
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	actionIndex := 2
	if kind == "MATCH" || kind == "FINAL" {
		actionIndex = 1
	}
	if actionIndex >= len(parts) && len(parts) == 2 && kind != "MATCH" && kind != "FINAL" {
		// Rule-provider payloads commonly omit the outbound. The provider's
		// caller chooses it, which here means the GCLASH selector.
		parts = append(parts, GroupName)
	}
	if actionIndex >= len(parts) || parts[0] == "" || parts[actionIndex] == "" {
		return "", fmt.Errorf("rule type or outbound is missing in %q", rule)
	}
	if kind != "MATCH" && kind != "FINAL" && parts[1] == "" {
		return "", fmt.Errorf("rule value is missing in %q", rule)
	}
	switch strings.ToUpper(parts[actionIndex]) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS":
		parts[actionIndex] = strings.ToUpper(parts[actionIndex])
	case "PROXY", "GCLASH":
		parts[actionIndex] = GroupName
	}
	return strings.Join(parts, ","), nil
}

// FetchRules downloads and validates one public rule document. Downloads use
// the same direct HTTP client as subscriptions and are bounded to 16 MiB.
func FetchRules(ctx context.Context, source RuleSubscription) ([]string, error) {
	return downloadRules(ctx, fetchClient, source)
}

func (e *Engine) fetchRules(ctx context.Context, source RuleSubscription) ([]string, error) {
	var rules []string
	err := e.withProxyRetry(ctx, fetchClient, "规则订阅 "+source.Name, func(client *http.Client) error {
		var err error
		rules, err = downloadRules(ctx, client, source)
		return err
	})
	return rules, err
}

func downloadRules(ctx context.Context, client *http.Client, source RuleSubscription) ([]string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "GClash/1.0 (mihomo)")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gclash: rule source %s returned HTTP %d", source.Name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	return ParseRules(body)
}

// mrsSource reports whether the source is a single remote .mrs document that
// the core downloads and updates itself through its rule-provider API.
func mrsSource(source RuleSubscription) bool {
	if source.Format == "mrs" {
		return true
	}
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(source.URL)), ".mrs")
}

// providerNameForSource returns the mihomo rule-provider name of a source.
func providerNameForSource(source RuleSubscription) string {
	if name := mrsProviderName(source.URL); name != "" {
		return name
	}
	return "rules-" + source.ID
}

// AddRuleSource persists a source and applies the configuration. An .mrs URL
// becomes a core-managed rule provider, so validation is the core's own
// download, triggered by Apply.
func (e *Engine) AddRuleSource(ctx context.Context, source RuleSubscription) ([]string, error) {
	if source.ID == "" {
		source.ID = newID()
	}
	if mrsSource(source) {
		source.Format = "mrs"
		source.Rules = nil
		id, err := e.store.AddRuleSource(source)
		if err != nil {
			return nil, err
		}
		if err := e.Apply(); err != nil {
			return nil, err
		}
		if err := e.updateRuleProvider(ctx, providerNameForSource(source)); err != nil {
			return nil, err
		}
		if err := e.store.MarkRuleSourceUpdated(id); err != nil {
			return nil, err
		}
		return nil, nil
	}
	rules, err := e.fetchRules(ctx, source)
	if err != nil {
		return nil, err
	}
	id, err := e.store.AddRuleSource(source)
	if err != nil {
		return nil, err
	}
	if err := e.store.ReplaceRules(id, rules); err != nil {
		return nil, err
	}
	if err := e.Apply(); err != nil {
		return nil, err
	}
	return rules, nil
}

// updateRuleProvider asks the running core to refresh one rule provider
// (PUT /providers/rules/:name). The core downloads the document itself, so no
// extraction or parsing happens in GClash.
func (e *Engine) updateRuleProvider(ctx context.Context, name string) error {
	client := e.Client()
	if client == nil || !e.Enabled || !e.ProcessAlive() {
		return fmt.Errorf("内核未运行，无法更新规则 %s", name)
	}
	return client.UpdateRuleProvider(ctx, name)
}

// RefreshRuleSource replaces the cached rules only after a complete download
// and successful parse, then hot-reloads the generated mihomo configuration.
// MRS sources delegate the download to the core's rule-provider update API.
func (e *Engine) RefreshRuleSource(ctx context.Context, id string) ([]string, error) {
	var target RuleSubscription
	found := false
	for _, source := range e.store.RuleSourceSummaries() {
		if source.ID == id {
			target, found = source.RuleSubscription, true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("gclash: rule source %s does not exist", id)
	}
	if mrsSource(target) {
		if err := e.updateRuleProvider(ctx, providerNameForSource(target)); err != nil {
			_ = e.store.SetRuleSourceError(id, err)
			e.Log("error", "规则更新失败：%s：%v", target.Name, err)
			return nil, err
		}
		if err := e.store.MarkRuleSourceUpdated(id); err != nil {
			return nil, err
		}
		e.Log("info", "规则已由内核更新：%s", target.Name)
		return nil, nil
	}
	rules, err := e.fetchRules(ctx, target)
	if err != nil {
		_ = e.store.SetRuleSourceError(id, err)
		e.Log("error", "规则更新失败：%s：%v", target.Name, err)
		return nil, err
	}
	if err := e.store.ReplaceRules(id, rules); err != nil {
		return nil, err
	}
	if err := e.Apply(); err != nil {
		return nil, err
	}
	e.Log("info", "规则已更新：%s（%d 条）", target.Name, len(rules))
	return rules, nil
}

// RefreshDueRuleSources refreshes enabled sources whose interval elapsed.
// Each source is updated independently; one failure never discards another
// source's rules or stops the remaining scheduled updates.
func (e *Engine) RefreshDueRuleSources(now time.Time) (updated int, failed int) {
	for _, source := range e.store.RuleSourceSummaries() {
		if !source.Enabled || source.Interval <= 0 {
			continue
		}
		if now.Sub(source.UpdatedAt) < time.Duration(source.Interval)*time.Hour {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		_, err := e.RefreshRuleSource(ctx, source.ID)
		cancel()
		if err != nil {
			failed++
		} else {
			updated++
		}
	}
	return updated, failed
}

// Rule origins reported by RuleEntries. The rules page groups a row by them and
// only the extra ones can be deleted, because the others belong to a document
// that the next refresh rewrites.
const (
	RuleOriginSource       = "source"
	RuleOriginSubscription = "subscription"
	RuleOriginExtra        = "extra"
	RuleOriginBuiltin      = "builtin"
	RuleOriginMatch        = "match"
)

// RuleEntry is one rule of the generated config together with where it came
// from, so the rules page can list the whole table at once and still say who
// owns each line.
type RuleEntry struct {
	Rule   string
	Source string
	Origin string
	// Index is the position inside Settings.ExtraRules for a hand-written
	// rule, so the list can delete exactly that entry. It is -1 otherwise.
	Index int
}

// RuleEntries renders the ordered rule table of a configuration. The order is
// the evaluation order: public sources, subscription rules, hand-written rules,
// the local-network fallback and finally the terminal MATCH.
func RuleEntries(state State) []RuleEntry {
	entries := make([]RuleEntry, 0, ruleCapacity(state))
	forEachRule(state, publicRuleProviders(state), func(entry RuleEntry) {
		entries = append(entries, entry)
	})
	return entries
}

// RuleEntries builds the table without first cloning every node and rule.
func (s *Store) RuleEntries() []RuleEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RuleEntries(s.state)
}

// RuleList is a read-only snapshot for the virtualized rules page. Adjacent
// rules from one source share a single label and origin.
type RuleList struct {
	rules []string
	spans []ruleSpan
}

type ruleSpan struct {
	first, extra   int
	origin, source string
}

func (s *Store) RuleList() RuleList {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := RuleList{rules: make([]string, 0, ruleCapacity(s.state))}
	forEachRule(s.state, publicRuleProviders(s.state), func(entry RuleEntry) {
		i := len(list.rules)
		var last ruleSpan
		if len(list.spans) > 0 {
			last = list.spans[len(list.spans)-1]
		}
		// Blank extra rules are skipped, so a gap starts a new index range.
		if last.origin != entry.Origin || last.source != entry.Source ||
			(entry.Index >= 0 && entry.Index != last.extra+i-last.first) {
			list.spans = append(list.spans, ruleSpan{i, entry.Index, entry.Origin, entry.Source})
		}
		list.rules = append(list.rules, entry.Rule)
	})
	return list
}

func (l RuleList) Len() int { return len(l.rules) }

func (l RuleList) At(i int) RuleEntry {
	span := l.spans[sort.Search(len(l.spans), func(j int) bool { return l.spans[j].first > i })-1]
	index := span.extra
	if index >= 0 {
		index += i - span.first
	}
	return RuleEntry{Rule: l.rules[i], Source: span.source, Origin: span.origin, Index: index}
}

func ruleCapacity(state State) int {
	n := 1 + len(state.Settings.ExtraRules) + max(len(state.Settings.RuleSet), len(DefaultRules))
	for _, source := range state.RuleSources {
		if source.Enabled {
			n += max(1, len(source.Rules))
		}
	}
	for _, sub := range state.Subscriptions {
		if sub.Enabled {
			n += len(sub.Rules)
		}
	}
	return n
}

// The config only needs rule strings. Share the ordering with the UI without
// allocating a second table of source labels and indices for the YAML encoder.
func forEachRule(state State, publicProviders map[string]ruleProvider, emit func(RuleEntry)) {
	add := func(origin, source, rule string) {
		emit(RuleEntry{Rule: rule, Source: source, Origin: origin, Index: -1})
	}
	for _, source := range state.RuleSources {
		if !source.Enabled {
			continue
		}
		label := source.Name
		if label == "" {
			label = SubscriptionName(source.URL)
		}
		if mrsSource(source) {
			add(RuleOriginSource, label, "RULE-SET,"+providerNameForSource(source)+","+GroupName)
			continue
		}
		for _, raw := range source.Rules {
			if rule := trimmedRule(raw); rule != "" {
				add(RuleOriginSource, label, rule)
			}
		}
	}
	// Subscription rules run next; PROXY outbounds were already rewritten to
	// the GCLASH selector when the document was parsed.
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		label := SubscriptionLabel(sub)
		for _, raw := range sub.Rules {
			if rule := trimmedRule(raw); rule != "" {
				if resolved, ok := subscriptionRule(sub, rule, publicProviders); ok {
					add(RuleOriginSubscription, label, resolved)
				}
			}
		}
	}
	for index, rule := range state.Settings.ExtraRules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		emit(RuleEntry{
			Rule: rule, Source: "新增", Origin: RuleOriginExtra, Index: index,
		})
	}
	builtin := "内置"
	if len(state.Settings.RuleSet) > 0 {
		builtin = "规则集"
	}
	for _, raw := range rulesFor(state.Settings) {
		if rule := trimmedRule(raw); rule != "" {
			add(RuleOriginBuiltin, builtin, rule)
		}
	}
	emit(RuleEntry{
		Rule: "MATCH," + GroupName, Source: "GClash", Origin: RuleOriginMatch, Index: -1,
	})
}

// Kind is the rule type of the entry, e.g. DOMAIN-SUFFIX or MATCH.
func (entry RuleEntry) Kind() string {
	rule := entry.Rule
	if index := strings.Index(rule, ","); index >= 0 {
		return rule[:index]
	}
	return rule
}

// DisplayRule labels only the outbound, leaving match values and options intact.
func (entry RuleEntry) DisplayRule() string {
	if !strings.Contains(entry.Rule, GroupName) {
		return entry.Rule
	}
	fields := splitLogicalRule(entry.Rule)
	policy := 2
	if fields[0] == "MATCH" || fields[0] == "FINAL" {
		policy = 1
	}
	if len(fields) <= policy || strings.TrimSpace(fields[policy]) != GroupName {
		return entry.Rule
	}
	fields[policy] = ProxyLabel(GroupName)
	return strings.Join(fields, ",")
}

// SubscriptionLabel is the human-readable name of a subscription, falling back
// to the URL-derived one so a nameless subscription still has a label.
func SubscriptionLabel(sub Subscription) string {
	if name := strings.TrimSpace(sub.Name); name != "" {
		return name
	}
	if name := SubscriptionName(sub.URL); name != "" {
		return name
	}
	return "订阅"
}

// Skip foreign terminal rules so the generated MATCH stays last.
func trimmedRule(rule string) string {
	rule = strings.TrimSpace(rule)
	kind, _, hasArgs := strings.Cut(rule, ",")
	if hasArgs && (strings.EqualFold(kind, "MATCH") || strings.EqualFold(kind, "FINAL")) {
		return ""
	}
	return rule
}

// intervalSeconds converts the source's update period to the provider's
// seconds-based interval. mihomo refreshes the file itself in the background.
func intervalSeconds(source RuleSubscription) int {
	if source.Interval <= 0 {
		return 86400
	}
	return source.Interval * 3600
}
