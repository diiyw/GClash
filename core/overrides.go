package core

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Overrides belong to the user, never to the downloaded cache.
type Overrides struct {
	DNS     map[string]any `json:"dns,omitempty" yaml:"dns,omitempty"`
	Hosts   map[string]any `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	Sniffer map[string]any `json:"sniffer,omitempty" yaml:"sniffer,omitempty"`
	Rules   RuleOverrides  `json:"rules,omitzero" yaml:"rules,omitempty"`
}

type RuleOverrides struct {
	Prepend []string `json:"prepend,omitempty" yaml:"prepend,omitempty"`
	Append  []string `json:"append,omitempty" yaml:"append,omitempty"`
	Delete  []string `json:"delete,omitempty" yaml:"delete,omitempty"`
}

func (o Overrides) clone() Overrides {
	for _, p := range []*map[string]any{&o.DNS, &o.Hosts, &o.Sniffer} {
		if *p != nil {
			*p = normalizeYAML(*p).(map[string]any)
		}
	}
	o.Rules = RuleOverrides{slices.Clone(o.Rules.Prepend), slices.Clone(o.Rules.Append), slices.Clone(o.Rules.Delete)}
	return o
}

func (o Overrides) YAML() string {
	if len(o.DNS)+len(o.Hosts)+len(o.Sniffer) == 0 && o.Rules.empty() {
		return ""
	}
	data, _ := yaml.Marshal(o)
	return string(data)
}

func (r RuleOverrides) empty() bool { return len(r.Prepend)+len(r.Append)+len(r.Delete) == 0 }

func (r RuleOverrides) apply(base []string) []string {
	if r.empty() {
		return base
	}
	removed := make(map[string]bool, len(r.Delete))
	for _, rule := range r.Delete {
		removed[rule] = true
	}
	out := make([]string, 0, len(base)+len(r.Prepend)+len(r.Append))
	out = append(out, r.Prepend...)
	for _, rule := range base {
		if !removed[rule] {
			out = append(out, rule)
		}
	}
	return append(out, r.Append...)
}

// Merge maps recursively. Lists are complete replacements. A null value
// removes one inherited key without changing the stored provider document.
func mergeSection(base, patch map[string]any) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = make(map[string]any)
	}
	for k, v := range patch {
		if v == nil {
			delete(out, k)
			continue
		}
		if child, ok := v.(map[string]any); ok {
			prev, _ := out[k].(map[string]any)
			v = mergeSection(prev, child)
		}
		out[k] = v
	}
	return out
}

func parseOverrides(raw string, sub *Subscription) (Overrides, error) {
	var o Overrides
	if strings.TrimSpace(raw) == "" {
		return o, nil
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&o); err != nil {
		return o, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return o, errors.New("覆写只允许一个 YAML 文档")
	}
	for _, key := range []string{"listen", "ipv6"} {
		if _, ok := o.DNS[key]; ok {
			return o, fmt.Errorf("dns.%s 由本机网络设置管理", key)
		}
	}
	for name, section := range map[string]map[string]any{"dns": o.DNS, "sniffer": o.Sniffer} {
		if value, ok := section["enable"]; ok && value != nil {
			if _, ok := value.(bool); !ok {
				return o, fmt.Errorf("%s.enable 应为 true 或 false", name)
			}
		}
	}
	if mode := o.DNS["enhanced-mode"]; mode != nil && mode != "fake-ip" && mode != "redir-host" && mode != "normal" {
		return o, errors.New("无效的 DNS enhanced-mode")
	}
	for _, key := range []string{"nameserver", "fallback", "default-nameserver", "proxy-server-nameserver", "direct-nameserver", "fake-ip-filter"} {
		if v := o.DNS[key]; v != nil {
			servers, ok := v.([]any)
			if !ok {
				return o, fmt.Errorf("dns.%s 需要列表", key)
			}
			for _, entry := range servers {
				if _, ok := entry.(string); !ok {
					return o, fmt.Errorf("dns.%s 列表项应为字符串", key)
				}
			}
		}
	}
	for key, value := range map[string]any{"dns.nameserver-policy": o.DNS["nameserver-policy"], "sniffer.sniff": o.Sniffer["sniff"]} {
		if value != nil {
			if _, ok := value.(map[string]any); !ok {
				return o, fmt.Errorf("%s 需要映射", key)
			}
		}
	}
	if !o.Rules.empty() {
		if sub == nil {
			return o, errors.New("请在对应订阅中设置规则覆写")
		}
		for _, list := range [][]string{o.Rules.Prepend, o.Rules.Append, o.Rules.Delete} {
			for i, line := range list {
				rule, err := normalizeRule(strings.TrimSpace(line), sub.Groups)
				if err != nil {
					return o, err
				}
				list[i] = rule
			}
		}
	}
	return o, nil
}

func (e *Engine) SetOverrides(id, raw string) error {
	return e.UpdateConfig(func(draft *Store) error {
		return draft.Update(func(s *State) error {
			var sub *Subscription
			target := &s.Settings.Overrides
			if id != "" {
				i := slices.IndexFunc(s.Subscriptions, func(v Subscription) bool { return v.ID == id })
				if i < 0 {
					return errors.New("订阅已删除")
				}
				sub = &s.Subscriptions[i]
				target = &sub.Overrides
			}
			o, err := parseOverrides(raw, sub)
			if err != nil {
				return err
			}
			if sub != nil && !o.Rules.empty() {
				public := publicRuleProviders(*s)
				for _, rules := range [][]string{o.Rules.Prepend, o.Rules.Append} {
					for _, rule := range rules {
						if _, ok := subscriptionRule(*sub, rule, public); !ok {
							return fmt.Errorf("规则覆写找不到对应的规则提供者：%s", rule)
						}
					}
				}
			}
			*target = o
			return nil
		})
	})
}

// Decode a visible row against the current profile before editing it. The
// rendered rule may contain scoped provider names or renamed outbounds.
func (s *Store) SubscriptionRuleDraft(entry RuleEntry) (Overrides, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	view := s.state.scopedProfiles()
	for i, sub := range view.Subscriptions {
		if sub.ID != entry.SubID || !sub.Enabled || entry.SubIndex < 0 || entry.SubIndex >= len(sub.Rules) {
			continue
		}
		rule, ok := subscriptionRule(sub, sub.Rules[entry.SubIndex], publicRuleProviders(view))
		if !ok || rule != entry.Rule {
			break
		}
		original := s.state.Subscriptions[i]
		o := original.Overrides.clone()
		raw := o.Rules.apply(original.Rules)
		idx := entry.SubIndex
		switch {
		case idx < len(o.Rules.Prepend):
			o.Rules.Prepend = slices.Delete(o.Rules.Prepend, idx, idx+1)
		case idx >= len(raw)-len(o.Rules.Append):
			idx -= len(raw) - len(o.Rules.Append)
			o.Rules.Append = slices.Delete(o.Rules.Append, idx, idx+1)
		default:
			o.Rules.Delete = append(o.Rules.Delete, raw[idx])
		}
		return o, nil
	}
	return Overrides{}, errors.New("规则已更新，请重新选择")
}
