package core

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestMRSProviderNameAndBehavior(t *testing.T) {
	if got := mrsProviderName("https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geosite-google.mrs"); got != "geosite-google" {
		t.Fatalf("provider name = %q", got)
	}
	if got := mrsProviderName("https://example.com/geo/geoip-cn.mrs"); got != "geoip-cn" {
		t.Fatalf("provider name = %q", got)
	}
	if got := mrsProviderBehavior("geoip-cn"); got != "ipcidr" {
		t.Fatalf("behavior = %q", got)
	}
	if got := mrsProviderBehavior("geosite-google"); got != "domain" {
		t.Fatalf("behavior = %q", got)
	}
	if got := mrsProviderBehavior("geolocation-cn"); got != "domain" {
		t.Fatalf("IP substring must not select ipcidr: %q", got)
	}
}

func TestBuildConfigWritesHTTPRuleProviders(t *testing.T) {
	state := State{Settings: DefaultSettings(), RuleSources: []RuleSubscription{
		{ID: "a", Enabled: true, Format: "mrs", URL: "https://example.com/geosite-google.mrs", Interval: 24},
		{ID: "b", Enabled: true, URL: "https://example.com/geoip-cn.mrs"},
		{ID: "c", Enabled: false, Format: "mrs", URL: "https://example.com/disabled.mrs"},
	}}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Providers map[string]struct {
			Type     string `yaml:"type"`
			Format   string `yaml:"format"`
			Behavior string `yaml:"behavior"`
			URL      string `yaml:"url"`
			Interval int    `yaml:"interval"`
		} `yaml:"rule-providers"`
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	google, ok := document.Providers["geosite-google"]
	if !ok || google.Type != "http" || google.Format != "mrs" || google.Behavior != "domain" || google.Interval != 86400 {
		t.Fatalf("incorrect provider: %#v", google)
	}
	cn, ok := document.Providers["geoip-cn"]
	if !ok || cn.Behavior != "ipcidr" {
		t.Fatalf("URL suffix must imply MRS: %#v", cn)
	}
	if _, exists := document.Providers["disabled"]; exists {
		t.Fatal("disabled source reached the config")
	}
	references := map[string]bool{}
	for _, rule := range document.Rules {
		if strings.HasPrefix(rule, "RULE-SET,") {
			references[rule] = true
		}
	}
	if !references["RULE-SET,geoip-cn,GCLASH"] || !references["RULE-SET,geosite-google,GCLASH"] {
		t.Fatalf("RULE-SET references missing: %#v", document.Rules)
	}
}
