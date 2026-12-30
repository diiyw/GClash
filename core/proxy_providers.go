package core

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Remote profiles can supply inline nodes and HTTP providers. As with rule
// providers, the core owns its cache path. Never import a local file reference.
type proxyProviders map[string]map[string]any

func (providers proxyProviders) usable() proxyProviders {
	out := make(proxyProviders, len(providers))
	for name, config := range providers {
		if strings.TrimSpace(name) == "" {
			continue
		}
		switch config["type"] {
		case "http":
			address, _ := config["url"].(string)
			if !ValidTestURL(address) {
				continue
			}
		case "inline":
			if payload, _ := config["payload"].([]any); len(payload) == 0 {
				continue
			}
		default:
			continue
		}
		config = maps.Clone(config)
		delete(config, "path")
		out[name] = config
	}
	return out
}

func (providers proxyProviders) clone() proxyProviders {
	out := maps.Clone(providers)
	for name, config := range providers {
		out[name] = normalizeYAML(config).(map[string]any)
	}
	return out
}

func providerNames(value any) []string {
	var names []string
	switch list := value.(type) {
	case []any:
		for _, item := range list {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
	case []string:
		names = list
	}
	return names
}

func (g Group) dynamic() bool {
	return g.Config["include-all"] == true || g.Config["include-all-proxies"] == true ||
		g.Config["include-all-providers"] == true || len(providerNames(g.Config["use"])) > 0
}

// Namespace each provider and its references together. "include-all-providers"
// is scoped to its subscription so an unrelated profile cannot change its list.
func (sub Subscription) runtimeGroup(g Group) Group {
	if !g.dynamic() {
		return g
	}
	g.Config = maps.Clone(g.Config)
	names := providerNames(g.Config["use"])
	if g.Config["include-all"] == true {
		delete(g.Config, "include-all")
		g.Config["include-all-proxies"] = true
		g.Config["include-all-providers"] = true
	}
	if g.Config["include-all-providers"] == true {
		names = slices.Sorted(maps.Keys(sub.ProxyProviders))
		delete(g.Config, "include-all-providers")
	}
	var refs []string
	for _, name := range names {
		if _, ok := sub.ProxyProviders[name]; ok {
			refs = append(refs, subscriptionRuleProviderName(sub, name))
		}
	}
	delete(g.Config, "use")
	if len(refs) > 0 {
		g.Config["use"] = refs
	}
	return g
}

func writeProxyProviders(builder *strings.Builder, state State) error {
	providers := make(proxyProviders)
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for name, config := range sub.ProxyProviders.usable() {
			providers[subscriptionRuleProviderName(sub, name)] = config
		}
	}
	if len(providers) == 0 {
		return nil
	}
	enc := yaml.NewEncoder(builder)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]proxyProviders{"proxy-providers": providers}); err != nil {
		return err
	}
	return enc.Close()
}

// Provider-only proxies appear in a group's All but not in /proxies. Keep
// occurrences separate when two providers contribute the same display name.
type ProviderMember struct {
	Alive    *bool         `json:"alive,omitempty"`
	Provider string        `json:"-"`
	Name     string        `json:"name"`
	Type     string        `json:"type"`
	History  []DelayRecord `json:"history"`
}

type providerInfo struct {
	Updated time.Time            `json:"updatedAt"`
	Quota   SubscriptionUserInfo `json:"subscriptionInfo"`
	Vehicle string               `json:"vehicleType"`
	Proxies []ProviderMember     `json:"proxies"`
}

func (p CoreProxy) ProviderMember(name string, occurrence int) (ProviderMember, bool) {
	candidates := p.ProviderMembers[name]
	if len(candidates) == 0 {
		return ProviderMember{}, false
	}
	if occurrence < 0 || occurrence >= len(candidates) {
		occurrence = 0
	}
	return candidates[occurrence], true
}

func (e *Engine) pickerProxies(ctx context.Context, client *Client) (map[string]CoreProxy, error) {
	proxies, err := client.Proxies(ctx)
	if err != nil {
		return nil, err
	}
	missing := false
	for _, group := range proxies {
		if slices.ContainsFunc(group.All, func(name string) bool { _, found := proxies[name]; return !found && !BuiltinProxy(name) }) {
			missing = true
			break
		}
	}
	if !missing {
		return proxies, nil
	}
	var data struct {
		Providers map[string]providerInfo `json:"providers"`
	}
	if _, err := client.do(ctx, http.MethodGet, "/providers/proxies", nil, &data); err == nil {
		resolveProviderMembers(proxies, data.Providers, e.store.NodeSnapshot().ProxyGroups())
	}
	return proxies, nil
}

func resolveProviderMembers(proxies map[string]CoreProxy, providers map[string]providerInfo, groups []Group) {
	candidates := make(map[string][]ProviderMember)
	for owner, provider := range providers {
		if strings.EqualFold(provider.Vehicle, "Compatible") {
			continue
		}
		for _, node := range provider.Proxies {
			if _, ok := proxies[node.Name]; ok {
				continue
			}
			node.Provider = owner
			candidates[node.Name] = append(candidates[node.Name], node)
		}
	}
	configs := make(map[string]Group, len(groups))
	for _, g := range groups {
		configs[g.Name] = g
	}
	for name, p := range proxies {
		if len(p.All) == 0 {
			continue
		}
		cfg := configs[name].Config
		owners := providerNames(cfg["use"])
		exclude, _ := cfg["exclude-type"].(string)
		excluded := strings.Split(strings.ToLower(exclude), "|")
		for _, member := range p.All {
			nodes := candidates[member]
			if len(nodes) == 0 || p.ProviderMembers[member] != nil {
				continue
			}
			if p.ProviderMembers == nil {
				p.ProviderMembers = make(map[string][]ProviderMember)
			}
			if len(nodes) == 1 {
				p.ProviderMembers[member] = nodes
				continue
			}
			for _, owner := range owners {
				for _, node := range nodes {
					if owner == node.Provider && !slices.Contains(excluded, strings.ToLower(node.Type)) {
						p.ProviderMembers[member] = append(p.ProviderMembers[member], node)
					}
				}
			}
		}
		proxies[name] = p
	}
}

// ProviderSubscription maps a live provider back to the subscription that
// contributed it, even when several subscriptions use the same provider name.
func (state State) ProviderSubscription(provider string) string {
	for _, sub := range state.Subscriptions {
		if !sub.Enabled {
			continue
		}
		for name := range sub.ProxyProviders {
			if subscriptionRuleProviderName(sub, name) == provider {
				return sub.ID
			}
		}
	}
	return ""
}
