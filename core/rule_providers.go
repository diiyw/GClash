package core

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type ruleProvider struct {
	Type      string              `json:"type" yaml:"type"`
	Behavior  string              `json:"behavior" yaml:"behavior"`
	Format    string              `json:"format,omitempty" yaml:"format,omitempty"`
	URL       string              `json:"url,omitempty" yaml:"url,omitempty"`
	Path      string              `json:"-" yaml:"path,omitempty"`
	Proxy     string              `json:"proxy,omitempty" yaml:"proxy,omitempty"`
	Interval  int                 `json:"interval,omitempty" yaml:"interval,omitempty"`
	SizeLimit int64               `json:"size-limit,omitempty" yaml:"size-limit,omitempty"`
	Header    map[string][]string `json:"header,omitempty" yaml:"header,omitempty"`
	Payload   rulePayload         `json:"payload,omitzero" yaml:"payload,omitempty"`
}

// Keep the YAML encoder for arbitrary provider names, headers and options.
// Append the large flat payload separately, one provider at a time.
func writeRuleProviders(builder *strings.Builder, providers map[string]ruleProvider) error {
	if len(providers) == 0 {
		return nil
	}
	builder.WriteString("rule-providers:\n")
	var buf bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(providers)) {
		provider := providers[name]
		payload := provider.Payload
		provider.Payload = rulePayload{}
		buf.Reset()
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(map[string]ruleProvider{name: provider}); err != nil {
			return err
		}
		for line := range bytes.Lines(buf.Bytes()) {
			builder.WriteString("  ")
			builder.Write(line)
		}
		if !payload.IsZero() {
			if err := payload.writeYAML(builder); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseSubscriptionRuleProviders(node yaml.Node) map[string]ruleProvider {
	if node.Kind == yaml.AliasNode {
		node = *node.Alias
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	providers := make(map[string]ruleProvider)
	for i := 0; i < len(node.Content); i += 2 {
		name, definition := node.Content[i].Value, node.Content[i+1]
		var provider ruleProvider
		if name == "" || definition.Decode(&provider) != nil {
			continue
		}
		switch provider.Behavior {
		case "domain", "ipcidr", "classical":
		default:
			continue
		}
		switch provider.Format {
		case "", "yaml", "text":
		case "mrs":
			if provider.Behavior == "classical" {
				continue
			}
		default:
			continue
		}
		switch provider.Type {
		case "http":
			address, err := url.Parse(provider.URL)
			if err != nil || address.Host == "" || (address.Scheme != "http" && address.Scheme != "https") || provider.Interval < 0 {
				continue
			}
		case "inline":
			if provider.Payload.IsZero() {
				continue
			}
		default:
			// A remote subscription cannot supply a local rule file.
			continue
		}
		provider.Path = ""
		providers[name] = provider
	}
	return providers
}

func cloneRuleProviders(providers map[string]ruleProvider) map[string]ruleProvider {
	cloned := maps.Clone(providers)
	for name, provider := range cloned {
		provider.Header = maps.Clone(provider.Header)
		for key, values := range provider.Header {
			provider.Header[key] = slices.Clone(values)
		}
		cloned[name] = provider
	}
	return cloned
}

func publicRuleProviders(state State) map[string]ruleProvider {
	providers := make(map[string]ruleProvider)
	for _, source := range state.RuleSources {
		if !source.Enabled || !mrsSource(source) {
			continue
		}
		name := providerNameForSource(source)
		if _, exists := providers[name]; !exists {
			providers[name] = ruleProvider{
				Type: "http", Behavior: mrsProviderBehavior(name), Format: "mrs",
				URL: source.URL, Path: "./rules/" + name + ".mrs", Interval: intervalSeconds(source),
			}
		}
	}
	return providers
}

// Subscription IDs keep equal provider names in different subscriptions independent.
func subscriptionRuleProviderName(sub Subscription, name string) string {
	id := sub.ID
	if id == "" {
		id = sub.URL
	}
	hash := sha256.Sum256([]byte(id))
	return fmt.Sprintf("sub.%x.%s", hash[:6], name)
}

func subscriptionRule(sub Subscription, rule string, public map[string]ruleProvider) (string, bool) {
	return resolveRuleProviders(rule, func(name string) (string, bool) {
		if _, found := sub.RuleProviders[name]; found {
			return subscriptionRuleProviderName(sub, name), true
		}
		_, found := public[name]
		return name, found
	})
}

// A logical rule is kept only when every operand can resolve its providers.
func resolveRuleProviders(rule string, resolve func(string) (string, bool)) (string, bool) {
	kind, rest, _ := strings.Cut(rule, ",")
	switch strings.ToUpper(strings.TrimSpace(kind)) {
	case "RULE-SET":
		name, suffix, hasSuffix := strings.Cut(rest, ",")
		alias, ok := resolve(strings.TrimSpace(name))
		if !ok {
			return "", false
		}
		if hasSuffix {
			return "RULE-SET," + alias + "," + suffix, true
		}
		return "RULE-SET," + alias, true
	case "SUB-RULE":
		fields := splitLogicalRule(rest)
		condition := strings.TrimSpace(fields[0])
		if len(fields) < 2 || len(condition) < 2 || condition[0] != '(' || condition[len(condition)-1] != ')' {
			return "", false
		}
		resolved, ok := resolveRuleProviders(condition[1:len(condition)-1], resolve)
		if !ok {
			return "", false
		}
		fields[0] = "(" + resolved + ")"
		return kind + "," + strings.Join(fields, ","), true
	case "AND", "OR", "NOT":
		fields := splitLogicalRule(rest)
		payload := strings.TrimSpace(fields[0])
		if len(payload) < 2 || payload[0] != '(' || payload[len(payload)-1] != ')' {
			return "", false
		}
		operands := splitLogicalRule(payload[1 : len(payload)-1])
		for i, operand := range operands {
			operand = strings.TrimSpace(operand)
			if len(operand) < 2 || operand[0] != '(' || operand[len(operand)-1] != ')' {
				return "", false
			}
			rewritten, ok := resolveRuleProviders(operand[1:len(operand)-1], resolve)
			if !ok {
				return "", false
			}
			operands[i] = "(" + rewritten + ")"
		}
		fields[0] = "(" + strings.Join(operands, ",") + ")"
		return kind + "," + strings.Join(fields, ","), true
	}
	return rule, true
}

// splitLogicalRule keeps comma-separated operands inside their parentheses.
func splitLogicalRule(rule string) []string {
	var fields []string
	depth, start := 0, 0
	for index, char := range rule {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				fields = append(fields, rule[start:index])
				start = index + 1
			}
		}
	}
	return append(fields, rule[start:])
}
