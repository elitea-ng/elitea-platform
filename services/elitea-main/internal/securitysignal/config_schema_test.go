package securitysignal

// The chart's values.schema.json bounds every main.securitySignals key with
// the bounds ConfigFromEnv checks at start-up (E0.10b, issue 2635): a value
// helm lint accepts must be a value elitea-main starts with, and the reverse.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

type schemaNode struct {
	Type                 string                 `json:"type"`
	Minimum              *float64               `json:"minimum"`
	Maximum              *float64               `json:"maximum"`
	Enum                 []string               `json:"enum"`
	Items                *schemaNode            `json:"items"`
	Not                  *schemaNode            `json:"not"`
	AdditionalProperties json.RawMessage        `json:"additionalProperties"`
	Properties           map[string]*schemaNode `json:"properties"`
}

func chartSecuritySignalsSchema(t *testing.T) *schemaNode {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "helm", "elitea", "values.schema.json"))
	if err != nil {
		t.Fatalf("read the chart schema: %v", err)
	}
	var root schemaNode
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("parse the chart schema: %v", err)
	}
	node := root.Properties["main"].Properties["securitySignals"]
	if node == nil {
		t.Fatal("values.schema.json has no main.securitySignals")
	}
	return node
}

// at returns the schema node of a chart key under main.securitySignals.
func (n *schemaNode) at(t *testing.T, chartKey string) *schemaNode {
	t.Helper()
	cur := n
	for _, part := range strings.Split(strings.TrimPrefix(chartKey, "main.securitySignals."), ".") {
		if cur == nil || cur.Properties[part] == nil {
			t.Fatalf("values.schema.json has no %s", chartKey)
		}
		cur = cur.Properties[part]
	}
	return cur
}

func TestChartSchemaHasTheGoBounds(t *testing.T) {
	schema := chartSecuritySignalsSchema(t)
	hours := func(d time.Duration) int { return int(d / time.Hour) }
	seconds := func(d time.Duration) int { return int(d / time.Second) }
	bounds := map[string][2]int{
		CoalescingWindowEnv:     {MinCoalescingWindowSeconds, MaxCoalescingWindowSeconds},
		AddressSweepIntervalEnv: {seconds(MinAddressSweepInterval), seconds(MaxAddressSweepInterval)},
		AddressSweepBatchEnv:    {MinAddressSweepBatch, MaxAddressSweepBatch},
		AuthenticatedBudgetEnv:  {MinBufferBudget, MaxBufferBudget},
		PreAuthBudgetEnv:        {MinBufferBudget, MaxBufferBudget},
		PreAuthTableSizeEnv:     {MinPreAuthTableSize, MaxPreAuthTableSize},
		PreAuthPrefixKeysEnv:    {1, MaxPreAuthPrefixKeys},
		RowCapPerKeyEnv:         {1, MaxRowCapPerKey},
		RowCapPerPrefixEnv:      {1, MaxRowCapPerPrefix},
		RowCapKeysEnv:           {MinRowCapKeys, MaxRowCapKeys},
		WindowSweepIntervalEnv:  {seconds(MinSweepInterval), seconds(MaxWindowSweepInterval)},
		WindowSweepGraceEnv:     {0, seconds(MaxWindowSweepGrace)},
	}
	for env, want := range bounds {
		key := ChartKey(env)
		n := schema.at(t, key)
		if n.Type != "integer" || n.Minimum == nil || n.Maximum == nil {
			t.Errorf("%s: schema type %q with min %v max %v, want a bounded integer", key, n.Type, n.Minimum, n.Maximum)
			continue
		}
		if got := [2]int{int(*n.Minimum), int(*n.Maximum)}; got != want {
			t.Errorf("%s (%s): schema bounds %v, Go bounds %v", key, env, got, want)
		}
	}

	// The ledger delay: 0 is automatic (DefaultAddressLedgerDelay), a set
	// value is within the Go bounds, and the gap between is refused.
	if DefaultAddressLedgerDelay != 0 {
		t.Fatalf("DefaultAddressLedgerDelay is %s; the chart's 0 means automatic", DefaultAddressLedgerDelay)
	}
	delay := schema.at(t, ChartKey(AddressLedgerDelayEnv))
	if delay.Minimum == nil || *delay.Minimum != 0 || delay.Maximum == nil || int(*delay.Maximum) != hours(MaxAddressLedgerDelay) ||
		delay.Not == nil || delay.Not.Minimum == nil || int(*delay.Not.Minimum) != 1 ||
		delay.Not.Maximum == nil || int(*delay.Not.Maximum) != hours(MinAddressLedgerDelay)-1 {
		t.Errorf("ledgerDelayHours: the schema must admit 0 and %d..%d only", hours(MinAddressLedgerDelay), hours(MaxAddressLedgerDelay))
	}

	enums := map[string][]string{
		ContentLevelCeilingEnv: ContentLevels(),
		DefaultIdentityModeEnv: IdentityModes(),
		AddressTruncationEnv:   AddressForms(),
	}
	for env, want := range enums {
		key := ChartKey(env)
		got := append([]string(nil), schema.at(t, key).Enum...)
		want = append([]string(nil), want...)
		sort.Strings(got)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: schema enum %v, Go %v", key, got, want)
		}
	}

	cats := schema.at(t, ChartKey(EnabledCategoriesEnv))
	if cats.Items == nil {
		t.Fatal("enabledCategories has no item schema")
	}
	got := append([]string(nil), cats.Items.Enum...)
	sort.Strings(got)
	if want := Categories(Builtin()); !reflect.DeepEqual(got, want) {
		t.Errorf("enabledCategories: schema enum %v, registry categories %v", got, want)
	}

	// Every variable ConfigFromEnv reads has a chart key in the schema, and
	// every object is closed, so a misspelt key fails helm lint.
	for _, env := range ConfigEnvNames() {
		schema.at(t, ChartKey(env))
	}
	var closed func(path string, n *schemaNode)
	closed = func(path string, n *schemaNode) {
		if n.Type != "object" {
			return
		}
		if string(n.AdditionalProperties) != "false" {
			t.Errorf("%s admits unknown keys", path)
		}
		for k, c := range n.Properties {
			closed(path+"."+k, c)
		}
	}
	closed("main.securitySignals", schema)
}
