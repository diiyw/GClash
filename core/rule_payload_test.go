package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestInlineRulePayloadRoundTrip(t *testing.T) {
	entries := []string{"true", "0", "#test", "例子.测试", "line\n  - injected", "a: b", "a\x00\v\a\x1b\u0085\u2028", "a\\b\"c"}
	for i := range 4096 {
		entries = append(entries, fmt.Sprintf("node-%d.example.org", i))
	}
	// Load the JSON array used by existing installations and backups.
	const name = "group: #1"
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backup := `{"subscriptions":[{"id":"sub","name":"local","enabled":true,"ruleProviders":{"group: #1":{"type":"inline","behavior":"domain","payload":` + string(raw) + `}}}]}`
	if err := store.ImportJSON([]byte(backup)); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	state := reopened.Snapshot()
	sub := state.Subscriptions[0]
	payload := sub.RuleProviders[name].Payload
	if len(payload.data) >= len(raw)/2 || payload.IsZero() {
		t.Fatalf("retained %d bytes for %d bytes of repetitive rules", len(payload.data), len(raw))
	}
	exported, err := reopened.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	type provider struct {
		Payload []string `json:"payload" yaml:"payload"`
	}
	var restored struct {
		Subscriptions []struct {
			Providers map[string]provider `json:"ruleProviders"`
		} `json:"subscriptions"`
	}
	if err := json.Unmarshal(exported, &restored); err != nil || !slices.Equal(restored.Subscriptions[0].Providers[name].Payload, entries) {
		t.Fatalf("backup did not preserve the string array: %v", err)
	}
	t.Setenv("GCLASH_NO_CORE", "1")
	engine := NewEngine(reopened)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	config := engine.Config()
	if engine.downloadConfig == "" || strings.Contains(engine.downloadConfig, "rule-providers:") || !strings.HasPrefix(config, engine.downloadConfig) {
		t.Fatal("invalid download probe config")
	}
	var doc struct {
		Providers map[string]provider `yaml:"rule-providers"`
	}
	if err := yaml.Unmarshal([]byte(config), &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Providers[subscriptionRuleProviderName(sub, name)].Payload; !slices.Equal(got, entries) {
		t.Fatal("generated YAML changed payload values or order")
	}
}

func TestInlineRulePayloadValidation(t *testing.T) {
	var payload rulePayload
	if err := json.Unmarshal([]byte(`["ok",42]`), &payload); err == nil {
		t.Fatal("accepted a non-string rule")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(`
empty: {type: inline, behavior: domain, payload: []}
small: {type: inline, behavior: domain, payload: [example.org]}
remote: {type: http, behavior: domain, url: 'https://example.org/rules'}
`), &doc); err != nil {
		t.Fatal(err)
	}
	providers := parseSubscriptionRuleProviders(*doc.Content[0])
	if len(providers) != 2 || providers["small"].Payload.IsZero() || providers["remote"].Type != "http" {
		t.Fatal("expected only the small inline and remote providers")
	}
	data, err := json.Marshal(providers["remote"])
	if err != nil || strings.Contains(string(data), "payload") {
		t.Fatalf("empty payload should stay omitted: %s, %v", data, err)
	}
}
