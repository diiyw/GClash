package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Remote documents supply routing policy. Listener addresses, controller
// credentials, local files and device ownership remain application settings.
func profileOption(key string) bool {
	switch key {
	case "dns", "hosts", "sniffer", "find-process-mode", "tcp-concurrent",
		"global-client-fingerprint", "keep-alive-idle", "keep-alive-interval",
		"disable-keep-alive", "udp-timeout", "geodata-mode", "geodata-loader",
		"geosite-matcher", "etag-support", "global-ua":
		return true
	}
	return false
}

func profileOptions(root *yaml.Node) (map[string]any, error) {
	options := make(map[string]any)
	if len(root.Content) == 0 {
		return options, nil
	}
	fields := root.Content[0].Content
	for i := 0; i+1 < len(fields); i += 2 {
		key := fields[i].Value
		if !profileOption(key) {
			continue
		}
		var value any
		if err := fields[i+1].Decode(&value); err != nil {
			return nil, fmt.Errorf("订阅字段 %s：%w", key, err)
		}
		value = normalizeYAML(value)
		if value == nil {
			continue
		}
		if key == "dns" || key == "hosts" || key == "sniffer" {
			m, ok := value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("订阅字段 %s 应为映射", key)
			}
			if key == "dns" {
				delete(m, "listen")
			}
		}
		options[key] = value
	}
	return options, nil
}

// DNS rule-set references share the namespace of the owning rule providers.
func scopedDNS(dns map[string]any, sub Subscription) map[string]any {
	result := maps.Clone(dns)
	resolve := func(key string) string {
		prefix, names, ok := strings.Cut(key, ":")
		if !ok || !strings.EqualFold(prefix, "rule-set") {
			return key
		}
		list := strings.Split(names, ",")
		for i, name := range list {
			name = strings.TrimSpace(name)
			if _, ok := sub.RuleProviders[name]; ok {
				list[i] = subscriptionRuleProviderName(sub, name)
			}
		}
		return prefix + ":" + strings.Join(list, ",")
	}
	if policy, ok := dns["nameserver-policy"].(map[string]any); ok {
		scoped := make(map[string]any, len(policy))
		for key, servers := range policy {
			scoped[resolve(key)] = servers
		}
		result["nameserver-policy"] = scoped
	}
	if filters, ok := dns["fake-ip-filter"].([]any); ok {
		scoped := slices.Clone(filters)
		for i, entry := range filters {
			if key, ok := entry.(string); ok {
				scoped[i] = resolve(key)
			}
		}
		result["fake-ip-filter"] = scoped
	}
	delete(result, "listen")
	return result
}

// Each section belongs to the first enabled profile that supplies it.
// Merge user edits before resolving references in the owner's namespace.
func (state State) profileSection(key string, global map[string]any) map[string]any {
	var owner Subscription
	var base, local map[string]any
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		switch key {
		case "dns":
			local = sub.Overrides.DNS
		case "hosts":
			local = sub.Overrides.Hosts
		case "sniffer":
			local = sub.Overrides.Sniffer
		}
		base, _ = sub.Options[key].(map[string]any)
		if base != nil || len(local) > 0 {
			owner = sub
			break
		}
	}
	if len(base) == 0 && key == "dns" {
		base = map[string]any{
			"enable": true, "enhanced-mode": "fake-ip", "fake-ip-range": "198.18.0.1/16",
			"nameserver": []string{"223.5.5.5", "119.29.29.29"},
			"fallback":   []string{"8.8.8.8", "1.1.1.1"}, "fallback-filter": map[string]any{"geoip": false},
		}
	}
	if base == nil && key == "sniffer" && state.Settings.Tun {
		base = defaultTunSniffer()
	}
	if base == nil && len(local) == 0 && len(global) == 0 {
		return nil
	}
	result := mergeSection(mergeSection(base, local), global)
	if key == "dns" {
		return scopedDNS(result, owner)
	}
	return result
}

func writeProfileOptions(b *strings.Builder, state State, bridge *tunBridge) error {
	options := make(map[string]any)
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for key, value := range sub.Options {
			if _, used := options[key]; !used && profileOption(key) && key != "dns" && key != "hosts" && key != "sniffer" {
				options[key] = value
			}
		}
	}
	overrides := state.Settings.Overrides
	if hosts := state.profileSection("hosts", overrides.Hosts); hosts != nil {
		options["hosts"] = hosts
	}
	if sniffer := state.profileSection("sniffer", overrides.Sniffer); sniffer != nil {
		options["sniffer"] = sniffer
	}
	dns := state.profileSection("dns", overrides.DNS)
	dns["ipv6"] = state.Settings.IPv6
	if state.Settings.Tun {
		dns["enable"] = true
	}
	if bridge != nil {
		dns["listen"] = fmt.Sprintf("127.0.0.1:%d", bridge.DNS)
	}
	options["dns"] = dns
	enc := yaml.NewEncoder(b)
	enc.SetIndent(2)
	if err := enc.Encode(options); err != nil {
		return err
	}
	return enc.Close()
}

func writeSubRules(b *strings.Builder, state State, public map[string]ruleProvider) error {
	lists := make(map[string][]string)
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for name, rules := range sub.SubRules {
			for _, rule := range rules {
				resolved, ok := subscriptionRule(sub, rule, public)
				if !ok {
					return fmt.Errorf("子规则 %s 找不到规则提供者：%s", name, rule)
				}
				lists[name] = append(lists[name], resolved)
			}
		}
	}
	if len(lists) == 0 {
		return nil
	}
	data, err := yaml.Marshal(map[string]any{"sub-rules": lists})
	if err == nil {
		b.Write(data)
	}
	return err
}

// Build a transient view so rules, the picker and mihomo use identical
// names. Never write generated aliases back into a subscription document.
func (state State) scopedProfiles() State {
	if len(state.Subscriptions) == 0 {
		return state
	}
	state.Subscriptions = slices.Clone(state.Subscriptions)
	state.Nodes = slices.Clone(state.Nodes)
	used := map[string]bool{GroupName: true, "DIRECT": true, "REJECT": true, "PASS": true, "REJECT-DROP": true}
	for _, g := range state.Groups {
		used[g.Name] = true
	}
	owners := make(map[string][]int)
	for i, n := range state.Nodes {
		used[n.Name] = true
		owners[n.SubID] = append(owners[n.SubID], i)
	}
	subNames := make(map[string]bool)
	for i := range state.Subscriptions {
		sub := &state.Subscriptions[i]
		if !sub.Enabled {
			continue
		}
		sub.Rules = sub.Overrides.Rules.apply(sub.Rules)
		groups := make(map[string]string)
		outbounds := make(map[string]string)
		for _, idx := range owners[sub.ID] {
			n := state.Nodes[idx]
			if n.Original != "" && n.Name != n.Original {
				outbounds[n.Original] = n.Name
			}
		}
		sub.Groups = cloneGroups(sub.Groups)
		for j := range sub.Groups {
			g := &sub.Groups[j]
			if name := uniqueName(used, g.Name, g.Type); name != g.Name {
				groups[g.Name], outbounds[g.Name] = name, name
				g.Name = name
			}
		}
		// Stored member lists already follow node renames.
		renameMembers(sub.Groups, groups)
		var members []string
		for j := range sub.Groups {
			g := &sub.Groups[j]
			if g.Config["include-all"] != true && g.Config["include-all-proxies"] != true {
				continue
			}
			if g.Config["include-all"] == true {
				g.Config["include-all-providers"] = true
			}
			delete(g.Config, "include-all")
			delete(g.Config, "include-all-proxies")
			if members == nil {
				for _, idx := range owners[sub.ID] {
					members = append(members, state.Nodes[idx].Name)
				}
				slices.Sort(members)
			}
			g.Proxies = append(g.Proxies, members...)
		}
		branches := make(map[string]string)
		for _, name := range slices.Sorted(maps.Keys(sub.SubRules)) {
			if alias := uniqueName(subNames, name, "sub"); alias != name {
				branches[name] = alias
			}
		}
		if len(outbounds) == 0 && len(branches) == 0 {
			continue
		}
		for _, idx := range owners[sub.ID] {
			node := &state.Nodes[idx]
			if target, ok := node.Config["dialer-proxy"].(string); ok && outbounds[target] != "" {
				node.Config = maps.Clone(node.Config)
				node.Config["dialer-proxy"] = outbounds[target]
			}
		}
		sub.rewriteProviderTargets(outbounds)
		sub.Rules = rewriteTargets(sub.Rules, outbounds, branches)
		lists := make(map[string][]string)
		for name, rules := range sub.SubRules {
			if alias := branches[name]; alias != "" {
				name = alias
			}
			lists[name] = rewriteTargets(rules, outbounds, branches)
		}
		sub.SubRules = lists
	}
	return state
}

func (sub *Subscription) rewriteProviderTargets(outbounds map[string]string) {
	sub.RuleProviders = maps.Clone(sub.RuleProviders)
	for name, provider := range sub.RuleProviders {
		if alias := outbounds[provider.Proxy]; alias != "" {
			provider.Proxy = alias
			sub.RuleProviders[name] = provider
		}
	}
	sub.ProxyProviders = sub.ProxyProviders.clone()
	for _, provider := range sub.ProxyProviders {
		if target, ok := provider["proxy"].(string); ok && outbounds[target] != "" {
			provider["proxy"] = outbounds[target]
		}
		payload, _ := provider["payload"].([]any)
		for _, item := range payload {
			node, _ := item.(map[string]any)
			if target, ok := node["dialer-proxy"].(string); ok && outbounds[target] != "" {
				node["dialer-proxy"] = outbounds[target]
			}
		}
	}
}

func rewriteTargets(rules []string, outbounds, branches map[string]string) []string {
	result := slices.Clone(rules)
	for i, rule := range result {
		fields := splitLogicalRule(rule)
		index, aliases := 2, outbounds
		if terminalKind(fields[0]) {
			index = 1
		} else if strings.EqualFold(fields[0], "SUB-RULE") {
			aliases = branches
		}
		if len(fields) > index {
			if alias := aliases[strings.TrimSpace(fields[index])]; alias != "" {
				fields[index] = alias
				result[i] = strings.Join(fields, ",")
			}
		}
	}
	return result
}
