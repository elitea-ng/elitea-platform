package executioninterrupt

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func contractSchema(t *testing.T, stems ...string) *jsonschema.Schema {
	t.Helper()
	compiler := jsonschema.NewCompiler()
	for _, stem := range append([]string{"fanout-member", "fanout-hierarchy"}, stems...) {
		raw, err := os.ReadFile(filepath.Join(contractDir, stem+".schema.json"))
		if err != nil {
			t.Fatal(err)
		}
		document, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if err := compiler.AddResource(schemaBaseURL+"elitea.pipeline."+stem+".v1", document); err != nil {
			t.Fatal(err)
		}
	}
	schema, err := compiler.Compile(schemaBaseURL + "elitea.pipeline." + stems[0] + ".v1")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestCardMemberFrontierIsTheMemberTier(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(contractDir, "fixtures", "fanout-interrupt-card-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	card, _, err := ParseCard(raw)
	if err != nil {
		t.Fatal(err)
	}
	frontier, err := card.MemberFrontier()
	if err != nil || frontier.ChildThread != "fo1_fd47d5a520dc10ff429e8c38e13656305daf31781c78c477db942ad604db4031" ||
		frontier.FanoutNode != "research" || frontier.Ordinal != 1 {
		t.Fatalf("frontier = %+v, %v", frontier, err)
	}
	if _, err := frontier.CanonicalJSON(); err != nil {
		t.Fatalf("derived frontier does not fit the stored bounds: %v", err)
	}
	coordinator, err := os.ReadFile(filepath.Join(contractDir, "fixtures", "fanout-interrupt-card-v1.coordinator.json"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, err := ParseCard(coordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parsed.MemberFrontier(); err == nil {
		t.Fatal("a coordinator card produced a member frontier")
	}
	// A member tier whose call id is not fo1_<64 hex> is refused.
	bad := bytes.Replace(raw, []byte(`"call_id":"fo1_fd47`), []byte(`"call_id":"fo1_XX47`), 1)
	if _, _, err := ParseCard(bad); err == nil {
		t.Fatal("malformed member call id accepted")
	}
}

func TestParseCardOrderedMemberTiers(t *testing.T) {
	fo := func(hexByte string) string { return MemberCallIDPrefix + strings.Repeat(hexByte, 32) }
	withPath := func(path []map[string]any, fanout any) []byte {
		return cardWith(t, func(card map[string]any) {
			card["parent_agent_path"] = path
			if len(path) == 0 {
				card["parent_agent_name"] = nil
				card["parent_agent_call_id"] = nil
			} else {
				last := path[len(path)-1]
				card["parent_agent_name"] = last["name"]
				card["parent_agent_call_id"] = last["call_id"]
			}
			if fanout == nil {
				card["fanout_v1"] = nil
				return
			}
			card["fanout_v1"] = fanout
		})
	}
	mapFanout := func(ord int) map[string]any {
		return map[string]any{"kind": "map", "node": "items", "activation": "0a1b2c3d4e5f6071", "member": "0", "ordinal": ord, "total": 64}
	}
	parFanout := func(ord int) map[string]any {
		return map[string]any{"kind": "parallel", "node": "inner", "activation": "1a2b3c4d5e6f7081", "member": "b1", "ordinal": ord, "total": 2}
	}

	// Valid 1..6 fo1_ tiers, interleaved non-fo1_ agent tier, outer Map ordinal 64
	// with inner Parallel ordinal 1, and trailing non-fo1_ agent tier after leaf fo1_.
	for count := 1; count <= MaxHierarchyTiers; count++ {
		path := make([]map[string]any, 0, count)
		for i := 0; i < count; i++ {
			ord := i + 1
			switch i {
			case count - 1:
				ord = 1
			case 0:
				ord = MaxFanoutOrdinal
			}
			path = append(path, map[string]any{"call_id": fo(string([]byte{'0' + byte(i), 'a'})), "name": "Fan", "sibling_ordinal": ord})
		}
		card, _, err := ParseCard(withPath(path, parFanout(1)))
		if err != nil {
			t.Fatalf("count=%d: unexpected error: %v", count, err)
		}
		wantLeaf := path[count-1]["call_id"].(string)
		frontier, err := card.MemberFrontier()
		if err != nil || card.MemberCallID != wantLeaf || frontier.ChildThread != wantLeaf || frontier.Ordinal != 1 {
			t.Fatalf("count=%d: card=%+v frontier=%+v err=%v", count, card, frontier, err)
		}
	}

	// Interleaved non-fo1_ agent tier and trailing non-fo1_ agent tier preserve leaf fo1_.
	interleaved := []map[string]any{
		{"call_id": fo("11"), "name": "OuterMap", "sibling_ordinal": 64},
		{"call_id": "call_mid", "name": "MidAgent"},
		{"call_id": fo("22"), "name": "InnerPar", "sibling_ordinal": 2},
		{"call_id": "call_leaf_agent", "name": "LeafAgent"},
	}
	card, _, err := ParseCard(withPath(interleaved, parFanout(2)))
	if err != nil || card.MemberCallID != fo("22") || card.Ordinal != 2 {
		t.Fatalf("interleaved: card=%+v err=%v", card, err)
	}

	// Valid outer ordinal 1 matching fanout_v1.ordinal with inner leaf ordinal 2 fails closed.
	invalid := map[string][]byte{
		"duplicate call_id": withPath([]map[string]any{
			{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 1},
			{"call_id": fo("aa"), "name": "Inner", "sibling_ordinal": 1},
		}, mapFanout(1)),
		"seven fo1_ tiers": withPath([]map[string]any{
			{"call_id": fo("01"), "name": "A", "sibling_ordinal": 1},
			{"call_id": fo("02"), "name": "B", "sibling_ordinal": 1},
			{"call_id": fo("03"), "name": "C", "sibling_ordinal": 1},
			{"call_id": fo("04"), "name": "D", "sibling_ordinal": 1},
			{"call_id": fo("05"), "name": "E", "sibling_ordinal": 1},
			{"call_id": fo("06"), "name": "F", "sibling_ordinal": 1},
			{"call_id": fo("07"), "name": "G", "sibling_ordinal": 1},
		}, mapFanout(1)),
		"non-leaf missing sibling_ordinal": withPath([]map[string]any{
			{"call_id": fo("aa"), "name": "Outer"},
			{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 1},
		}, mapFanout(1)),
		"non-leaf malformed call_id": withPath([]map[string]any{
			{"call_id": "fo1_nothex", "name": "Outer", "sibling_ordinal": 1},
			{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 1},
		}, mapFanout(1)),
		"non-leaf ordinal 0": withPath([]map[string]any{
			{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 0},
			{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 1},
		}, mapFanout(1)),
		"non-leaf ordinal 65": withPath([]map[string]any{
			{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 65},
			{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 1},
		}, mapFanout(1)),
		"non-leaf matches while leaf mismatches": withPath([]map[string]any{
			{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 1},
			{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 2},
		}, parFanout(1)),
		"fo1_ tier with nil fanout_v1": cardWith(t, func(c map[string]any) {
			c["fanout_v1"] = nil
			c["parent_agent_name"] = "Outer"
			c["parent_agent_call_id"] = fo("aa")
			c["parent_agent_path"] = []map[string]any{{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 1}}
		}),
		"parent_agent_call_id mismatch against leaf": cardWith(t, func(c map[string]any) {
			c["fanout_v1"] = parFanout(2)
			c["parent_agent_name"] = "Inner"
			c["parent_agent_call_id"] = fo("aa")
			c["parent_agent_path"] = []map[string]any{
				{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 1},
				{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 2},
			}
		}),
		"parent_agent_name mismatch against leaf": cardWith(t, func(c map[string]any) {
			c["fanout_v1"] = parFanout(2)
			c["parent_agent_name"] = "TrustedReviewer"
			c["parent_agent_call_id"] = fo("bb")
			c["parent_agent_path"] = []map[string]any{
				{"call_id": fo("aa"), "name": "Outer", "sibling_ordinal": 1},
				{"call_id": fo("bb"), "name": "Inner", "sibling_ordinal": 2},
			}
		}),
		"empty path with non-empty parent fields": cardWith(t, func(c map[string]any) {
			c["fanout_v1"] = nil
			c["parent_agent_name"] = "Outer"
			c["parent_agent_call_id"] = fo("aa")
			c["parent_agent_path"] = []map[string]any{}
		}),
	}
	for name, raw := range invalid {
		if _, _, err := ParseCard(raw); err == nil {
			t.Errorf("%s: expected ErrInvalidCard, got nil", name)
		}
	}
}

func TestResolvedMetadataMatchesTheContract(t *testing.T) {
	schema := contractSchema(t, "fanout-interrupt-resolved")
	answer := ActionAnswer
	for name, resolved := range map[string]Resolved{
		"decided":    {InterruptKey: strings.Repeat("ab", 32), InterruptID: "ask:1", State: StateDecided, Revision: 2, Action: &answer},
		"cancelled":  {InterruptKey: strings.Repeat("ab", 32), InterruptID: "ask:1", State: StateCancelled, Revision: 3},
		"superseded": {InterruptKey: strings.Repeat("ab", 32), InterruptID: "ask:1", State: StateSuperseded, Revision: 2},
	} {
		encoded, err := resolved.ResolvedMetadataJSON()
		if err != nil {
			t.Fatal(name, err)
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
		if err != nil || schema.Validate(value) != nil {
			t.Fatalf("%s: %s does not validate: %v", name, encoded, schema.Validate(value))
		}
	}
	fixture, err := os.ReadFile(filepath.Join(contractDir, "fixtures", "fanout-interrupt-resolved-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		InterruptKey string `json:"interrupt_key"`
		InterruptID  string `json:"interrupt_id"`
		Action       Action `json:"action"`
		Revision     int64  `json:"revision"`
	}
	if err := json.Unmarshal(fixture, &want); err != nil {
		t.Fatal(err)
	}
	got, err := Resolved{InterruptKey: want.InterruptKey, InterruptID: want.InterruptID, State: StateDecided, Revision: want.Revision, Action: &want.Action}.ResolvedMetadataJSON()
	if err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("canonical resolved metadata differs from the fixture:\n%s\n%s", got, fixture)
	}
	for name, invalid := range map[string]Resolved{
		"decided without action":  {InterruptKey: strings.Repeat("ab", 32), InterruptID: "x", State: StateDecided, Revision: 2},
		"cancel with action":      {InterruptKey: strings.Repeat("ab", 32), InterruptID: "x", State: StateCancelled, Revision: 2, Action: &answer},
		"consumed is not emitted": {InterruptKey: strings.Repeat("ab", 32), InterruptID: "x", State: StateConsumed, Revision: 3},
	} {
		if _, err := invalid.ResolvedMetadataJSON(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestAckResultIsTheCanonicalFixture(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join(contractDir, "fixtures", "fanout-interrupt-ack-result-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := AckResult{InterruptKey: "93ba421dbbbcc4f07e5b3366f081d1ef3ac983c422a3b9e48ed1fbe05b2d6a87", State: StateConsumed, Revision: 3}.CanonicalJSON()
	if err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("ack result:\n%s\n%s", got, fixture)
	}
	if _, err := (AckResult{InterruptKey: strings.Repeat("ab", 32), State: StateDecided, Revision: 2}).CanonicalJSON(); err == nil {
		t.Fatal("an ACK result in state DECIDED was written")
	}
}

// TestFetchEntryAtLimitAndLimitPlusOne: one canonical fetch entry is bounded
// at 65536 bytes. A valid decision body (<= 8192 bytes) can never reach it;
// the bound is a defensive check on the stored row, proven here exactly.
func TestFetchEntryAtLimitAndLimitPlusOne(t *testing.T) {
	entry := FetchedDecision{InterruptKey: strings.Repeat("ab", 32), InterruptID: "ask:1", Revision: 2,
		RequestID: strings.Repeat("cd", 32), Action: ActionAnswer, DecisionSHA256: strings.Repeat("ef", 32)}
	size, err := entry.CanonicalSize()
	if err != nil {
		t.Fatal(err)
	}
	entry.Value = strings.Repeat("v", MaxFetchEntryBytes-size)
	if size, _ := entry.CanonicalSize(); size != MaxFetchEntryBytes || !entry.WithinFetchLimit() {
		t.Fatalf("at the limit: %d", size)
	}
	entry.Value += "v"
	if entry.WithinFetchLimit() {
		t.Fatal("limit+1 entry accepted")
	}
}
