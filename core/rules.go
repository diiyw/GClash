package core

import (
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
	if err := yaml.Unmarshal(body, &document); err == nil {
		switch {
		case len(document.Rules) > 0:
			entries = document.Rules
		case len(document.Payload) > 0:
			entries = document.Payload
		}
	}
	if len(entries) == 0 {
		entries = strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
	}
	rules := make([]string, 0, len(entries))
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
	return rules, nil
}

func normalizeRule(rule string) (string, error) {
	parts := strings.Split(rule, ",")
	if len(parts) < 2 {
		return "", fmt.Errorf("invalid rule %q", rule)
	}
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	kind := strings.ToUpper(parts[0])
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "GClash/1.0 (mihomo)")
	response, err := fetchClient.Do(request)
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
	rules, err := FetchRules(ctx, source)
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
	for _, source := range e.store.Snapshot().RuleSources {
		if source.ID == id {
			target, found = source, true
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
	rules, err := FetchRules(ctx, target)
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
	for _, source := range e.store.Snapshot().RuleSources {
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
	entries := make([]RuleEntry, 0, 32)
	add := func(origin, source string, rules []string) {
		for _, rule := range rules {
			entries = append(entries, RuleEntry{Rule: rule, Source: source, Origin: origin, Index: -1})
		}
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
			add(RuleOriginSource, label, []string{"RULE-SET," + providerNameForSource(source) + "," + GroupName})
			continue
		}
		add(RuleOriginSource, label, trimmedRules(source.Rules))
	}
	// Subscription rules run next; PROXY outbounds were already rewritten to
	// the GCLASH selector when the document was parsed.
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		add(RuleOriginSubscription, SubscriptionLabel(sub), trimmedRules(sub.Rules))
	}
	for index, rule := range state.Settings.ExtraRules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		entries = append(entries, RuleEntry{
			Rule: rule, Source: "新增", Origin: RuleOriginExtra, Index: index,
		})
	}
	builtin := "内置"
	if len(state.Settings.RuleSet) > 0 {
		builtin = "规则集"
	}
	add(RuleOriginBuiltin, builtin, trimmedRules(rulesFor(state.Settings)))
	return append(entries, RuleEntry{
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

// rulesForState combines hand-written settings with enabled public sources.
// Downloaded rules take precedence over the local-network fallback, and every
// MATCH from a source is removed so the application's terminal MATCH stays last.
func rulesForState(state State) []string {
	entries := RuleEntries(state)
	combined := make([]string, 0, len(entries))
	for _, entry := range entries {
		combined = append(combined, entry.Rule)
	}
	return combined
}

// trimmedRules drops blank lines and foreign terminal MATCH entries.
func trimmedRules(rules []string) []string {
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" || strings.HasPrefix(strings.ToUpper(rule), "MATCH,") || strings.HasPrefix(strings.ToUpper(rule), "FINAL,") {
			continue
		}
		out = append(out, rule)
	}
	return out
}

// writeRuleProviders renders the rule-providers block. MRS sources are plain
// http providers the core fetches itself; updates go through the core's own
// PUT /providers/rules/:name endpoint.
func writeRuleProviders(builder *strings.Builder, state State) {
	providers := make([]string, 0, len(state.RuleSources))
	entries := make([]RuleSubscription, 0, len(state.RuleSources))
	for _, source := range state.RuleSources {
		if !source.Enabled || !mrsSource(source) {
			continue
		}
		name := providerNameForSource(source)
		duplicate := false
		for _, existing := range providers {
			if existing == name {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		providers = append(providers, name)
		entries = append(entries, source)
	}
	if len(providers) == 0 {
		return
	}
	order := make([]int, len(providers))
	for index := range order {
		order[index] = index
	}
	sort.SliceStable(order, func(i, j int) bool { return providers[order[i]] < providers[order[j]] })
	builder.WriteString("rule-providers:\n")
	for _, index := range order {
		source := entries[index]
		name := providers[index]
		fmt.Fprintf(builder, "  %s:\n", name)
		builder.WriteString("    type: http\n")
		fmt.Fprintf(builder, "    url: %s\n", quoteIfNeeded(source.URL))
		fmt.Fprintf(builder, "    format: mrs\n")
		fmt.Fprintf(builder, "    behavior: %s\n", mrsProviderBehavior(name))
		fmt.Fprintf(builder, "    interval: %d\n", intervalSeconds(source))
		builder.WriteString("    path: ./rules/" + name + ".mrs\n")
	}
}

// intervalSeconds converts the source's update period to the provider's
// seconds-based interval. mihomo refreshes the file itself in the background.
func intervalSeconds(source RuleSubscription) int {
	if source.Interval <= 0 {
		return 86400
	}
	return source.Interval * 3600
}
