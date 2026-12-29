package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestParseRulesFormats(t *testing.T) {
	for name, body := range map[string]string{
		"rules":   "rules:\n  - DOMAIN-SUFFIX,example.com,PROXY\n  - MATCH,REJECT\n",
		"payload": "payload:\n  - DOMAIN-SUFFIX,example.com\n  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve\n",
		"plain":   "# comment\nDOMAIN,example.com,GCLASH\nIP-CIDR6,::1/128,DIRECT,no-resolve\n",
		"yaml":    "- DOMAIN-SUFFIX,example.com,REJECT\n",
	} {
		t.Run(name, func(t *testing.T) {
			rules, err := ParseRules([]byte(body))
			if err != nil {
				t.Fatal(err)
			}
			if len(rules) == 0 || !strings.Contains(rules[0], "example.com") {
				t.Fatalf("unexpected rules %#v", rules)
			}
			if name == "rules" && rules[0] != "DOMAIN-SUFFIX,example.com,GCLASH" {
				t.Fatalf("PROXY was not redirected: %q", rules[0])
			}
			if name == "payload" && rules[0] != "DOMAIN-SUFFIX,example.com,GCLASH" {
				t.Fatalf("missing outbound did not get a default: %q", rules[0])
			}
		})
	}
}

func TestDisplayRuleOnlyLabelsTheOutbound(t *testing.T) {
	for rule, want := range map[string]string{
		"MATCH,GCLASH":                         "MATCH,默认出口",
		"DOMAIN-KEYWORD,GCLASH,DIRECT":         "DOMAIN-KEYWORD,GCLASH,DIRECT",
		"DOMAIN,example.com,GCLASH-2":          "DOMAIN,example.com,GCLASH-2",
		"IP-CIDR,10.0.0.0/8,GCLASH,no-resolve": "IP-CIDR,10.0.0.0/8,默认出口,no-resolve",
		"NOT,((DOMAIN-KEYWORD,GCLASH)),GCLASH": "NOT,((DOMAIN-KEYWORD,GCLASH)),默认出口",
	} {
		if got := (RuleEntry{Rule: rule}).DisplayRule(); got != want {
			t.Errorf("display %q = %q, want %q", rule, got, want)
		}
	}
}

func TestParseRulesRejectsInvalidDocument(t *testing.T) {
	if _, err := ParseRules([]byte("not a rule\n")); err == nil {
		t.Fatal("invalid rule was accepted")
	}
}

func TestBuildConfigMergesPublicRules(t *testing.T) {
	state := State{Settings: DefaultSettings(), RuleSources: []RuleSubscription{
		{Enabled: true, Rules: []string{"DOMAIN-SUFFIX,public.example,GCLASH", "MATCH,REJECT"}},
		{Enabled: false, Rules: []string{"DOMAIN-SUFFIX,disabled.example,DIRECT"}},
	}}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	if document.Rules[0] != "DOMAIN-SUFFIX,public.example,GCLASH" {
		t.Fatalf("public rule does not have priority: %#v", document.Rules)
	}
	for _, rule := range document.Rules {
		if strings.Contains(rule, "disabled.example") {
			t.Fatal("disabled source reached generated config")
		}
	}
	if document.Rules[len(document.Rules)-1] != "MATCH,GCLASH" {
		t.Fatalf("unexpected terminal rule: %#v", document.Rules)
	}
}

// TestRuleEntriesMatchConfig keeps the rules page honest: the merged list is
// exactly the rule table the generated config carries, in the same order.
func TestRuleEntriesMatchConfig(t *testing.T) {
	settings := DefaultSettings()
	settings.ExtraRules = []string{"DOMAIN-SUFFIX,extra.example,DIRECT", " "}
	state := State{
		Settings: settings,
		RuleSources: []RuleSubscription{
			{Enabled: true, Name: "geosite", Format: "mrs", URL: "https://example.com/geosite-google.mrs"},
			{Enabled: true, Rules: []string{"DOMAIN-SUFFIX,public.example,GCLASH"}},
			{Enabled: false, Rules: []string{"DOMAIN-SUFFIX,disabled.example,DIRECT"}},
		},
		Subscriptions: []Subscription{
			{Enabled: true, Name: "机场", Rules: []string{"DOMAIN-SUFFIX,sub.example,DIRECT"}},
		},
	}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	entries := RuleEntries(state)
	if len(entries) != len(document.Rules) {
		t.Fatalf("entries = %d, config rules = %d", len(entries), len(document.Rules))
	}
	for index, entry := range entries {
		if entry.Rule != document.Rules[index] {
			t.Fatalf("entry %d = %q, config = %q", index, entry.Rule, document.Rules[index])
		}
	}
	// Only hand-written rules carry an index, because only they can be deleted
	// from the list; the others belong to a document that rewrites them.
	extra := 0
	for _, entry := range entries {
		switch entry.Origin {
		case RuleOriginExtra:
			extra++
			if entry.Index != 0 {
				t.Fatalf("extra rule index = %d", entry.Index)
			}
		case RuleOriginSubscription:
			if entry.Source != "机场" {
				t.Fatalf("subscription label = %q", entry.Source)
			}
			if entry.Index != -1 {
				t.Fatalf("subscription rule should have no index: %d", entry.Index)
			}
		}
	}
	if extra != 1 {
		t.Fatalf("extra rules = %d", extra)
	}
	if last := entries[len(entries)-1]; last.Rule != "MATCH,"+GroupName || last.Origin != RuleOriginMatch {
		t.Fatalf("terminal entry = %#v", last)
	}
}

func TestBuildConfigRuleOrder(t *testing.T) {
	settings := DefaultSettings()
	settings.ExtraRules = []string{"DOMAIN-SUFFIX,extra.example,DIRECT"}
	state := State{
		Settings: settings,
		RuleSources: []RuleSubscription{
			{Enabled: true, Format: "mrs", URL: "https://example.com/geosite-google.mrs"},
			{Enabled: true, Rules: []string{"DOMAIN-SUFFIX,public.example,GCLASH"}},
		},
		Subscriptions: []Subscription{
			{Enabled: true, Rules: []string{
				"RULE-SET,claude,GCLASH",
				"NOT,((RULE-SET,claude)),DIRECT",
				"DOMAIN-SUFFIX,sub.example,DIRECT",
				"MATCH,REJECT",
			}},
			{Enabled: false, Rules: []string{"DOMAIN-SUFFIX,suboff.example,DIRECT"}},
		},
	}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"RULE-SET,geosite-google,GCLASH",
		"DOMAIN-SUFFIX,public.example,GCLASH",
		"DOMAIN-SUFFIX,sub.example,DIRECT",
		"DOMAIN-SUFFIX,extra.example,DIRECT",
	}
	rules := document.Rules[:len(want)]
	for index, expected := range want {
		if rules[index] != expected {
			t.Fatalf("rule %d = %q, want %q (all: %#v)", index, rules[index], expected, document.Rules)
		}
	}
	for _, rule := range document.Rules {
		if strings.Contains(rule, "suboff.example") || strings.Contains(rule, "claude") {
			t.Fatalf("disabled or unavailable rule reached the config: %q", rule)
		}
	}
	if document.Rules[len(document.Rules)-1] != "MATCH,REJECT" {
		t.Fatalf("terminal rule missing: %#v", document.Rules)
	}
}

func TestSubscriptionDocumentRulesAreParsed(t *testing.T) {
	body := []byte(`proxies:
  - name: n1
    type: socks5
    server: 1.2.3.4
    port: 1080
rules:
  - DOMAIN-SUFFIX,example.com,PROXY
  - MATCH,DIRECT
`)
	nodes, _, rules, err := ParseSubscriptionDocument(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 {
		t.Fatalf("nodes = %d", len(nodes))
	}
	if len(rules) != 2 || rules[0] != "DOMAIN-SUFFIX,example.com,GCLASH" || rules[1] != "MATCH,DIRECT" {
		t.Fatalf("subscription rules = %#v", rules)
	}
}

func TestRefreshRuleSourceAndScheduledUpdate(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "1")
	t.Setenv("GCLASH_HOME", t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("payload:\n  - DOMAIN-SUFFIX,scheduled.example\n"))
	}))
	defer server.Close()
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddRuleSource(RuleSubscription{Name: "public", URL: server.URL, Interval: 24})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	rules, err := engine.RefreshRuleSource(context.Background(), id)
	if err != nil || len(rules) != 1 {
		t.Fatalf("refresh = %d rules, %v", len(rules), err)
	}
	updated, failed := engine.RefreshDueRuleSources(time.Now())
	if updated != 0 || failed != 0 || requests.Load() != 1 {
		t.Fatalf("fresh source updated too early: %d %d %d", updated, failed, requests.Load())
	}
	updated, failed = engine.RefreshDueRuleSources(time.Now().Add(25 * time.Hour))
	if updated != 1 || failed != 0 || requests.Load() != 2 {
		t.Fatalf("due source was not updated: %d %d %d", updated, failed, requests.Load())
	}
	if !strings.Contains(engine.Config(), "DOMAIN-SUFFIX,scheduled.example,GCLASH") {
		t.Fatalf("downloaded rule missing from config:\n%s", engine.Config())
	}
}

func TestRuleSourceFailureKeepsCachedRules(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "1")
	t.Setenv("GCLASH_HOME", t.TempDir())
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("DOMAIN-SUFFIX,cached.example,DIRECT\n"))
	}))
	defer server.Close()
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddRuleSource(RuleSubscription{Name: "public", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	if _, err := engine.RefreshRuleSource(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	if _, err := engine.RefreshRuleSource(context.Background(), id); err == nil {
		t.Fatal("failed update returned no error")
	}
	source := store.Snapshot().RuleSources[0]
	if source.LastError == "" || len(source.Rules) != 1 || source.Rules[0] != "DOMAIN-SUFFIX,cached.example,DIRECT" {
		t.Fatalf("cached rules were not retained: %#v", source)
	}
}

func TestRuleSourceStoreRoundTrip(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddRuleSource(RuleSubscription{URL: "https://example.com/rules.yaml", Interval: 12})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceRules(id, []string{"DOMAIN,example.com,DIRECT"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRuleSourceInterval(id, 72); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRuleSourceEnabled(id, false); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	source := reopened.Snapshot().RuleSources[0]
	if source.ID != id || source.Interval != 72 || source.Enabled || len(source.Rules) != 1 {
		t.Fatalf("round trip lost rule source: %#v", source)
	}
	snapshot := reopened.Snapshot()
	snapshot.RuleSources[0].Rules[0] = "changed"
	if reopened.Snapshot().RuleSources[0].Rules[0] == "changed" {
		t.Fatal("snapshot exposed mutable cached rules")
	}
}

func TestRuleListPreservesSourceAndExtraIndices(t *testing.T) {
	state := State{
		Settings:      Settings{ExtraRules: []string{"DOMAIN,first,DIRECT", " ", "DOMAIN,third,REJECT", "DOMAIN,fourth,DIRECT"}},
		RuleSources:   []RuleSubscription{{Name: "same", Enabled: true, Rules: []string{"DOMAIN,x,DIRECT", "MATCH,REJECT"}}},
		Subscriptions: []Subscription{{Name: "same", Enabled: true, Rules: []string{"DOMAIN,y,DIRECT", "RULE-SET,missing,DIRECT"}}},
	}
	store := &Store{state: state}
	list := store.RuleList()
	want := RuleEntries(state)
	if list.Len() != len(want) {
		t.Fatalf("got %d rules, want %d", list.Len(), len(want))
	}
	for i, entry := range want {
		if got := list.At(i); got != entry {
			t.Errorf("rule %d = %+v, want %+v", i, got, entry)
		}
	}
}

func TestGeneratedRuleScalarsRoundTrip(t *testing.T) {
	state := State{Settings: DefaultSettings()}
	state.Settings.ExtraRules = []string{
		"DOMAIN,例子.测试,🇯🇵 日本",
		"DOMAIN-REGEX,^[a-z]+\\.example$,a: b #c",
		"DOMAIN,quoted,\"test\"\n  - MATCH,REJECT",
		"DOMAIN,control,\x00\v\a\x1b\u0085\u2028x",
		"DOMAIN,bytes," + strings.Repeat("\xff", 120),
	}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(config), &decoded); err != nil {
		t.Fatal(err)
	}
	want := RuleEntries(state)
	if len(decoded.Rules) != len(want) {
		t.Fatalf("got %d rules, want %d", len(decoded.Rules), len(want))
	}
	for i, entry := range want {
		if got := decoded.Rules[i]; got != entry.Rule {
			t.Errorf("rule %d = %q, want %q", i, got, entry.Rule)
		}
	}
}

func TestNormalizeDecodedRulesAndPlainList(t *testing.T) {
	const body = "proxies: [{name: test, type: http, server: example.com, port: 80}]\nrules:\n"
	const first = "DOMAIN,example.com,GCLASH"
	const second = "AND,((NETWORK,TCP),(DST-PORT,443)),DIRECT"
	plain, err := ParseRules([]byte("# comment\r\n- DOMAIN, example.com, proxy\r\n\r\n" + second + "\r\n"))
	if err != nil || len(plain) != 2 || plain[0] != first || plain[1] != second {
		t.Fatalf("plain rules: %q, %v", plain, err)
	}
	for _, entries := range []string{
		"  - '# comment'\n  - DOMAIN, example.com, proxy\n  - " + second,
		"  - |\n    DOMAIN, example.com, proxy\n    " + second,
	} {
		_, _, rules, err := ParseSubscriptionDocument([]byte(body + entries))
		if err != nil || len(rules) != 2 || rules[0] != first || rules[1] != second {
			t.Fatalf("subscription rules: %q, %v", rules, err)
		}
	}
	nodes, _, rules, err := ParseSubscriptionDocument([]byte(body + "  - " + first + "\n  - invalid"))
	if err != nil || len(nodes) != 1 || len(rules) != 0 {
		t.Fatal("invalid rule must discard the rule list but preserve usable nodes")
	}
}

func TestRuleSubscriptionProxyRetry(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusBadGateway)
	}))
	defer origin.Close()
	engine := engineWithProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != origin.URL+"/rules" {
			t.Errorf("unexpected proxy request %q", r.RequestURI)
		}
		w.Write([]byte("DOMAIN,example.com,DIRECT\n"))
	})
	rules, err := engine.fetchRules(t.Context(), RuleSubscription{URL: origin.URL + "/rules"})
	if err != nil || len(rules) != 1 || rules[0] != "DOMAIN,example.com,DIRECT" {
		t.Fatalf("rules=%v err=%v", rules, err)
	}
}

func TestSubscriptionMatchOrderAndFallback(t *testing.T) {
	state := State{
		Settings: DefaultSettings(),
		Subscriptions: []Subscription{
			{Name: "disabled", Rules: []string{"MATCH,REJECT"}},
			{Name: "pruned", Enabled: true, Rules: []string{"MATCH,missing"}, Groups: []Group{
				{Name: "missing", Type: "select", Proxies: []string{"gone"}},
			}},
			{Name: "first", Enabled: true, Rules: []string{"FINAL,节点选择"}, Groups: []Group{
				{Name: "节点选择", Type: "select", Proxies: []string{"DIRECT"}},
			}},
			{Name: "second", Enabled: true, Rules: []string{"DOMAIN,later.example,REJECT", "MATCH,DIRECT"}},
		},
	}
	state.Settings.ExtraRules = []string{"DOMAIN,extra.example,DIRECT", "MATCH,REJECT"}
	check := func(target, source string) {
		t.Helper()
		config, err := BuildConfig(state)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct{ Rules []string }
		if err := yaml.Unmarshal([]byte(config), &doc); err != nil {
			t.Fatal(err)
		}
		store := &Store{state: state}
		list := store.RuleList()
		last := list.At(list.Len() - 1)
		if last.Rule != "MATCH,"+target || last.Origin != RuleOriginMatch || last.Source != source ||
			doc.Rules[len(doc.Rules)-1] != last.Rule || store.NodeSnapshot().MatchTarget != target {
			t.Fatalf("inconsistent terminal rule: %+v, %v", last, doc.Rules)
		}
		for _, rule := range doc.Rules[:len(doc.Rules)-1] {
			if trimmedRule(rule) == "" {
				t.Fatalf("early catch-all: %q", rule)
			}
		}
	}
	check("节点选择", "first")
	if selectors, selected := (&Store{state: state}).NodeSnapshot().ProxyView(nil).OverviewEntries(RuleUsage{}, ""); selectors[selected].Name != "节点选择" {
		t.Fatalf("picker did not start with the subscription selector: %+v", selectors)
	}
	state.Subscriptions[2].Enabled = false
	check("DIRECT", "second")
	state.Subscriptions[3].Enabled = false
	check(GroupName, "GClash")
}

func TestSubscriptionPreservesNamedProxySelector(t *testing.T) {
	_, _, rules, err := ParseSubscriptionDocument([]byte(`proxies:
  - {name: n, type: socks5, server: 127.0.0.1, port: 1080}
proxy-groups:
  - {name: Proxy, type: select, proxies: [n]}
rules:
  - DOMAIN,x.example,Proxy
  - MATCH,Proxy
`))
	if err != nil || strings.Join(rules, "|") != "DOMAIN,x.example,Proxy|MATCH,Proxy" {
		t.Fatalf("named selector lost: %v, %v", rules, err)
	}
}

func TestSubscriptionMatchRenamedNode(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *State) error {
		s.Subscriptions = []Subscription{{ID: "sub", Enabled: true, Rules: []string{"MATCH,Japan"}}}
		s.Nodes = []Node{
			{Name: "Japan", Type: "http", Server: "localhost"},
			{Name: "Japan 2", Original: "Japan", SubID: "sub", Type: "http", Server: "localhost"},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.NodeSnapshot().MatchTarget; got != "Japan 2" {
		t.Fatalf("resolved to a different provider's node: %s", got)
	}
	if err := store.SetSubscriptionEnabled("sub", false); err != nil {
		t.Fatal(err)
	}
	if got := store.NodeSnapshot().MatchTarget; got != GroupName {
		t.Fatalf("stale catch-all after disabling the subscription: %s", got)
	}
}
