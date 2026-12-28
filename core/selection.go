package core

import (
	"context"
	"slices"
	"strings"
	"time"
)

// followParent chooses the first manual parent in profile order. The generated
// GCLASH selector is last. GLOBAL belongs exclusively to global mode.
func (e *Engine) followParent(ctx context.Context, client *Client, proxies map[string]CoreProxy, group string) string {
	state := e.store.NodeSnapshot()
	groups := configGroups(state, configNodes(state))
	parent := GroupName
	for _, candidate := range groups {
		if candidate.Type == "select" && candidate.Name != GlobalModeGroup && slices.Contains(candidate.Proxies, group) {
			parent = candidate.Name
			break
		}
	}
	proxy := proxies[parent]
	if parent == group || !strings.EqualFold(proxy.Type, "Selector") || proxy.Now == group || !slices.Contains(proxy.All, group) {
		return ""
	}

	// Failure to inspect the optional parent must not prevent a manual pick.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rules, err := client.Rules(ctx)
	if err != nil {
		e.Log("warning", "无法读取分流规则，跳过自动切换父分组：%v", err)
		return ""
	}
	if shouldFollow(proxies, rules, group, parent) {
		return parent
	}
	return ""
}

// Walk active chains only. A group used by even one specific rule is already
// useful on its own, so switching it must not redirect unrelated traffic.
func shouldFollow(proxies map[string]CoreProxy, rules []CoreRule, group, parent string) bool {
	seen := make(map[string]bool)
	for _, rule := range rules {
		for name := rule.Proxy; name != "" && !seen[name]; name = proxies[name].Now {
			if name == group {
				return false
			}
			seen[name] = true
		}
	}
	// A profile may nest its manual selectors several levels deep. The
	// synthetic fallback, however, matters only if some rule actually uses it.
	return parent != GroupName || seen[parent]
}
