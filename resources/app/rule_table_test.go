package app

import (
	"testing"

	"gclash/core"
)

func TestRuleFilterKeepsOriginalIndices(t *testing.T) {
	store, err := core.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		state.RuleSources = []core.RuleSubscription{{Name: "来自 École", Enabled: true, Rules: []string{"DOMAIN,test.example,DIRECT"}}}
		state.Settings.ExtraRules = []string{"DOMAIN,first.example,DIRECT", "", "DOMAIN-SUFFIX,第二.example,REJECT"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	table := ruleTable{list: store.RuleList()}
	table.filter("éCOLE example", "DOMAIN")
	if table.count != 1 || table.extraIndex(0) != -1 || table.entry(0).Source != "来自 École" {
		t.Fatal("multi-term source filter failed")
	}
	table.filter("第二 ReJeCt", "DOMAIN-SUFFIX")
	if table.count != 1 || table.extraIndex(0) != 2 {
		t.Fatal("filtered row lost original extra-rule index")
	}
	table.filter("missing", "")
	if table.count != 0 || table.extraIndex(0) != -1 {
		t.Fatal("empty search retained a match")
	}
	table.filter("", "")
	if table.count != table.list.Len() || table.extraIndex(2) != 2 {
		t.Fatal("clearing the filter did not restore all rows")
	}
}
