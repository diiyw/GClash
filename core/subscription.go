package core

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// tryBase64 decodes standard, URL-safe, padded and unpadded base64 payloads.
func tryBase64(value string) (string, error) {
	value = strings.TrimSpace(value)
	value = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\r', '\n', '\t':
			return -1
		}
		return r
	}, value)
	if value == "" {
		return "", fmt.Errorf("empty payload")
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, encoding := range encodings {
		if decoded, err := encoding.DecodeString(value); err == nil {
			return string(decoded), nil
		}
	}
	return "", fmt.Errorf("not base64")
}

type parsedSubscription struct {
	nodes          []Node
	groups         []Group
	rules          []string
	ruleProviders  map[string]ruleProvider
	proxyProviders proxyProviders
	options        map[string]any
	subRules       map[string][]string
}

// parseProxyDocument reads the proxies and the routing configuration they use.
func parseProxyDocument(body []byte) (parsedSubscription, error) {
	var document struct {
		Proxies        []map[string]any    `yaml:"proxies"`
		ProxyGroups    []map[string]any    `yaml:"proxy-groups"`
		Rules          []string            `yaml:"rules"`
		ProxyProviders proxyProviders      `yaml:"proxy-providers"`
		RuleProviders  yaml.Node           `yaml:"rule-providers"`
		SubRules       map[string][]string `yaml:"sub-rules"`
	}
	var root yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(&root); err != nil {
		return parsedSubscription{}, fmt.Errorf("gclash: subscription yaml: %w", err)
	}
	if err := decoder.Decode(new(yaml.Node)); err != io.EOF {
		return parsedSubscription{}, fmt.Errorf("订阅只允许一个 YAML 文档")
	}
	preserveShortIDs(&root)
	if err := root.Decode(&document); err != nil {
		return parsedSubscription{}, fmt.Errorf("gclash: subscription yaml: %w", err)
	}
	seen := make(map[string]bool)
	nodes := make([]Node, 0, len(document.Proxies))
	for index, entry := range document.Proxies {
		node, err := nodeFromMapping(entry)
		if err != nil {
			return parsedSubscription{}, fmt.Errorf("gclash: proxy %d: %w", index, err)
		}
		if node.Name == "" || seen[node.Name] {
			return parsedSubscription{}, fmt.Errorf("订阅节点 %d 名称为空或重复：%q", index+1, node.Name)
		}
		if node.Server == "" && node.Type != "direct" && node.Type != "reject" && node.Type != "dns" && node.Type != "wireguard" {
			return parsedSubscription{}, fmt.Errorf("订阅节点 %q 缺少服务器地址", node.Name)
		}
		seen[node.Name] = true
		nodes = append(nodes, node)
	}
	groups := make([]Group, 0, len(document.ProxyGroups))
	for index, entry := range document.ProxyGroups {
		group, err := groupFromMapping(entry)
		if err != nil {
			return parsedSubscription{}, fmt.Errorf("gclash: proxy group %d: %w", index, err)
		}
		if seen[group.Name] {
			return parsedSubscription{}, fmt.Errorf("订阅中的分组名称重复：%q", group.Name)
		}
		seen[group.Name] = true
		groups = append(groups, group)
	}
	providers := document.ProxyProviders.usable()
	if len(nodes) == 0 && len(providers) == 0 {
		return parsedSubscription{}, fmt.Errorf("gclash: subscription contains no proxies")
	}
	// YAML already decoded the list. Only multiline scalars need splitting.
	entries := document.Rules
	for _, entry := range entries {
		if strings.Contains(entry, "\n") {
			entries = strings.Split(strings.Join(entries, "\n"), "\n")
			break
		}
	}
	var rules []string
	var err error
	if len(entries) != 0 {
		if rules, err = normalizeRules(entries, groups); err != nil {
			return parsedSubscription{}, fmt.Errorf("订阅规则错误：%w", err)
		}
	}
	for name, list := range document.SubRules {
		if document.SubRules[name], err = normalizeRules(list, groups); err != nil {
			return parsedSubscription{}, fmt.Errorf("子规则 %s：%w", name, err)
		}
	}
	options, err := profileOptions(&root)
	if err != nil {
		return parsedSubscription{}, err
	}
	return parsedSubscription{
		options: options, subRules: document.SubRules,
		nodes: nodes, groups: groups, rules: rules,
		ruleProviders:  parseSubscriptionRuleProviders(document.RuleProviders),
		proxyProviders: providers,
	}, nil
}

// groupFromMapping turns one proxy-group mapping into a Group.
func groupFromMapping(entry map[string]any) (Group, error) {
	name, _ := entry["name"].(string)
	kind, _ := entry["type"].(string)
	if name == "" {
		return Group{}, fmt.Errorf("proxy group name is missing")
	}
	if kind == "" {
		return Group{}, fmt.Errorf("proxy group %s has no type", name)
	}
	group := Group{Name: name, Type: strings.ToLower(kind), Config: map[string]any{}}
	for key, value := range entry {
		switch key {
		case "name", "type":
		case "proxies":
			names, _ := value.([]any)
			for _, item := range names {
				if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
					group.Proxies = append(group.Proxies, text)
				}
			}
		case "url":
			group.URL, _ = value.(string)
		case "interval":
			group.Interval = intValue(value)
		default:
			group.Config[key] = normalizeYAML(value)
		}
	}
	return group, nil
}

// builtinProxy reports whether the name belongs to mihomo itself and therefore
// must never be renamed or filtered out.
func builtinProxy(name string) bool {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "PASS-RULE", "COMPATIBLE", "GLOBAL":
		return true
	}
	return false
}

// BuiltinProxy reports whether the name is one of mihomo's built-in proxies,
// such as DIRECT. The UI shows these as cards even though the store keeps no
// node record for them.
func BuiltinProxy(name string) bool {
	return builtinProxy(name)
}

// groupsFromSubscription keeps a subscription's groups but drops members that
// are not part of this node set, plus any group that ends up empty.
func groupsFromSubscription(groups []Group, nodes []Node) []Group {
	available := make(map[string]bool, len(nodes)+len(groups))
	for _, node := range nodes {
		available[node.Name] = true
	}
	for _, group := range groups {
		available[group.Name] = true
	}
	for _, builtin := range []string{"DIRECT", "REJECT", "REJECT-DROP", "PASS", "PASS-RULE", "COMPATIBLE"} {
		available[builtin] = true
	}

	out := make([]Group, 0, len(groups))
	for _, group := range groups {
		kept := make([]string, 0, len(group.Proxies))
		for _, member := range group.Proxies {
			if available[member] {
				kept = append(kept, member)
			}
		}
		if len(kept) == 0 && !group.dynamic() {
			continue
		}
		group.Proxies = kept
		out = append(out, group)
	}
	return out
}

// nodeFromMapping turns one mihomo proxy mapping into a Node.
func nodeFromMapping(entry map[string]any) (Node, error) {
	name, _ := entry["name"].(string)
	kind, _ := entry["type"].(string)
	if kind == "" {
		return Node{}, fmt.Errorf("proxy type is missing")
	}
	node := Node{Name: name, Type: strings.ToLower(kind), Config: map[string]any{}}
	for key, value := range entry {
		if key == "name" {
			continue
		}
		node.Config[key] = normalizeYAML(value)
	}
	node.Config["name"] = ""
	node.Server, _ = node.Config["server"].(string)
	node.Port = intValue(node.Config["port"])
	return node, nil
}

// normalizeYAML converts YAML decodings into JSON friendly values so the node
// can be persisted and re-encoded cheaply.
func normalizeYAML(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = normalizeYAML(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[fmt.Sprint(key)] = normalizeYAML(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normalizeYAML(item)
		}
		return out
	default:
		return value
	}
}

// Resolve scalar types before decoding any maps. Walking Content (not Alias)
// visits anchored mappings once without following recursive aliases.
func preserveShortIDs(node *yaml.Node) {
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 1 && node.Content[i-1].Value == "short-id" &&
			child.Kind == yaml.ScalarNode && (child.Tag == "!!float" || child.Tag == "!!int") {
			child.Tag = "!!str"
		}
		preserveShortIDs(child)
	}
}
