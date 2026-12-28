package auditexport

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// signalFixtureNames is the set of golden fixtures for the signal stream.
var signalFixtureNames = []string{
	"security_signal_full.golden.json",
	"security_signal_minimal.golden.json",
	"platform_sink_test.golden.json",
	"chain_checkpoint.golden.json",
	"chain_link.golden.json",
}

const signalFixturesDir = "../../../../libs/jsonschema/audit/v2/fixtures"

func loadSignalFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(signalFixturesDir, name))
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSignalFixturesValidate(t *testing.T) {
	schema := compileSchema(t)
	for _, name := range signalFixtureNames {
		t.Run(name, func(t *testing.T) {
			v := loadSignalFixture(t, name)
			if err := validate(t, schema, v); err != nil {
				t.Fatalf("golden fixture does not validate: %v", err)
			}
		})
	}
}

func TestSignalFixtureRoundTrip(t *testing.T) {
	for _, name := range signalFixtureNames {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(signalFixturesDir, name))
			if err != nil {
				t.Fatal(err)
			}
			var v map[string]any
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			var event Event
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			// Re-marshal through the Go types: the fields that the schema
			// defines survive the round-trip.
			marshaled, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			var roundTrip map[string]any
			if err := json.Unmarshal(marshaled, &roundTrip); err != nil {
				t.Fatal(err)
			}
			schema := compileSchema(t)
			if err := validate(t, schema, roundTrip); err != nil {
				t.Fatalf("event does not validate after a Go round-trip: %v", err)
			}
			if reflect.TypeOf(v) == nil || reflect.TypeOf(roundTrip) == nil {
				t.Fatal("fixture and round trip did not decode as maps")
			}
			if !jsonSemanticEqual(v, roundTrip) {
				t.Fatalf("round trip differs from the fixture:\n got %s\nwant %s", mustJSON(t, roundTrip), mustJSON(t, v))
			}
		})
	}
}

func TestSignalTypePattern(t *testing.T) {
	schema := compileSchema(t)
	full := loadSignalFixture(t, "security_signal_full.golden.json")
	// A new, unregistered type that matches the pattern validates: the
	// signal.type changes, as a real forward-compatible rollout would.
	signal := full["signal"].(map[string]any)
	signal["type"] = "derived.my_new_type"
	signal["category"] = "derived"
	full["event_type"] = "security_signal.derived.my_new_type"
	full["action"] = "derived.my_new_type"
	if err := validate(t, schema, full); err != nil {
		t.Fatalf("an unknown but well-formed signal type was refused: %v", err)
	}
	// A signal type that does not match the pattern is refused.
	bad := loadSignalFixture(t, "security_signal_full.golden.json")
	signalBad := bad["signal"].(map[string]any)
	signalBad["type"] = "Not-A_dotted_name"
	if err := validate(t, schema, bad); err == nil {
		t.Fatal("a signal type that does not match the pattern was accepted")
	}
}

func TestSignalBoundsEnforced(t *testing.T) {
	schema := compileSchema(t)
	cases := map[string]func(map[string]any){
		"17 labels": func(v map[string]any) {
			signal := v["signal"].(map[string]any)
			labels := make([]string, 17)
			for i := range labels {
				labels[i] = "label"
			}
			signal["labels"] = labels
		},
		"21 folded ids": func(v map[string]any) {
			signal := v["signal"].(map[string]any)
			folded := make([]string, 21)
			for i := range folded {
				folded[i] = "0192f0c1-7b6e-7c3a-8f00-00000000000a"
			}
			signal["folded"] = folded
		},
		"unknown disposition": func(v map[string]any) {
			v["signal"].(map[string]any)["disposition"] = "frobnicate"
		},
		"unknown severity": func(v map[string]any) {
			v["signal"].(map[string]any)["severity"] = "urgent"
		},
		"unknown provenance kind": func(v map[string]any) {
			v["signal"].(map[string]any)["provenance"] = map[string]any{"kind": "the_future"}
		},
		// The excerpt content level (E7.2c): at most 256 characters.
		"257-character excerpt": func(v map[string]any) {
			v["signal"].(map[string]any)["evidence"] = map[string]any{"ref": "r", "excerpt": strings.Repeat("ж", 257)}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			v := loadSignalFixture(t, "security_signal_full.golden.json")
			mutate(v)
			if err := validate(t, schema, v); err == nil {
				t.Fatal("schema accepted a signal that violates a bound")
			}
		})
	}
}

func TestSignalChainRules(t *testing.T) {
	schema := compileSchema(t)
	// A platform.sink_test signal carries no chain.
	test := loadSignalFixture(t, "platform_sink_test.golden.json")
	if err := validate(t, schema, test); err != nil {
		t.Fatalf("platform.sink_test with no chain was refused: %v", err)
	}
	// Any other signal with no chain is refused.
	minimal := loadSignalFixture(t, "security_signal_minimal.golden.json")
	delete(minimal, "chain")
	if err := validate(t, schema, minimal); err == nil {
		t.Fatal("a signal event without a chain was accepted")
	}
}

func TestSignalOnNonSignalSourceRefused(t *testing.T) {
	schema := compileSchema(t)
	for _, name := range []string{"admin_audit_role_use", "admin_audit_no_roles"} {
		t.Run(name, func(t *testing.T) {
			v := map[string]any{}
			raw, err := os.ReadFile(filepath.Join("../../../../libs/jsonschema/audit/v2/testdata", name+".golden.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatal(err)
			}
			v["signal"] = map[string]any{"type": "access.authn_failed", "taxonomy_version": "1.0.0", "category": "access", "severity": "medium"}
			if err := validate(t, schema, v); err == nil {
				t.Fatal("a non-security_signal event carrying a signal object was accepted")
			}
		})
	}
}

func TestSignalFixtureRoundTripMarshalStable(t *testing.T) {
	// Guard: the Go round trip of a full signal fixture is deterministic.
	full := loadSignalFixture(t, "security_signal_full.golden.json")
	var event Event
	raw, _ := json.Marshal(full)
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	first, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var again Event
	if err := json.Unmarshal(first, &again); err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("round trip is not stable:\n%s\n%s", first, second)
	}
}

func TestSignalCheckpointEventRule(t *testing.T) {
	schema := compileSchema(t)
	// A chain.checkpoint event carries no signal and no chain.
	v := loadSignalFixture(t, "chain_checkpoint.golden.json")
	if err := validate(t, schema, v); err != nil {
		t.Fatalf("chain.checkpoint was refused: %v", err)
	}
	// A checkpoint with a signal is refused.
	vWithSignal := loadSignalFixture(t, "chain_checkpoint.golden.json")
	vWithSignal["signal"] = map[string]any{"type": "access.authn_failed", "taxonomy_version": "1.0.0", "category": "access", "severity": "medium"}
	if err := validate(t, schema, vWithSignal); err == nil {
		t.Fatal("a chain.checkpoint event carrying a signal was accepted")
	}
	// A checkpoint with a chain is refused.
	vWithChain := loadSignalFixture(t, "chain_checkpoint.golden.json")
	vWithChain["chain"] = map[string]any{"partition": "3", "sequence": 1, "prev_hash": strings.Repeat("0", 64), "hash": strings.Repeat("2", 64)}
	if err := validate(t, schema, vWithChain); err == nil {
		t.Fatal("a chain.checkpoint event carrying a chain was accepted")
	}
}

func TestSignalEventTypeIsFreeForm(t *testing.T) {
	// The event_type field is free-form; the signal.type pattern is what bounds
	// the dotted name. An event_type with no signal type component at all
	// validates, provided the signal object itself is well-formed.
	schema := compileSchema(t)
	v := loadSignalFixture(t, "security_signal_full.golden.json")
	v["event_type"] = "custom.free_form_type"
	if err := validate(t, schema, v); err != nil {
		t.Fatalf("a free-form event_type was refused: %v", err)
	}
}

func TestSignalUnmappedSourcesRejectSignal(t *testing.T) {
	// security_audit and run_step events must not carry the signal object.
	schema := compileSchema(t)
	chain := map[string]any{"partition": "run:run-1", "sequence": 1, "prev_hash": strings.Repeat("0", 64), "hash": strings.Repeat("1", 64)}
	cases := []struct {
		name   string
		source string
		event  string
	}{
		{"run_step", "run_step", "run_step.model_call"},
		{"security_audit", "security_audit", "ai.elitea.security.v1.decision"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := map[string]any{
				"schema": "elitea.audit.v1", "event_id": "0192f0c1-7b6e-7c3a-8f00-000000000050",
				"time": "2026-11-25T09:30:00Z", "source": c.source, "event_type": c.event,
				"tenant": map[string]any{"project_id": 3},
				"actor":  map[string]any{"type": "agent", "id": "agent-1"},
				"action": "run", "outcome": "success",
				"chain":   chain,
				"signal":  map[string]any{"type": "access.authn_failed", "taxonomy_version": "1.0.0", "category": "access", "severity": "medium"},
				"details": map[string]any{"reasons": []string{}, "authorization_epoch": 1, "revocation_epoch": 1},
			}
			if c.source == "security_audit" {
				v["ocsf"] = map[string]any{"class_uid": 3003, "category_uid": 3}
			}
			if err := validate(t, schema, v); err == nil {
				t.Fatalf("a %s event carrying a signal object was accepted", c.source)
			}
		})
	}
}

// jsonSemanticEqual compares two decoded JSON values semantically: encoding/json
// sorts map keys, so re-marshalled documents are canonically comparable while
// key order is free. It is not a strict type check: the schema validation is the
// strict check, this is the dropped-field check.
func jsonSemanticEqual(a, b any) bool {
	aj, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(aj) == string(bj)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSignalTypeCategoryConsistency(t *testing.T) {
	// JSON Schema cannot express these invariants; the producer test checks
	// them. The golden fixture is the only producer surface before E0.8a.
	full := loadSignalFixture(t, "security_signal_full.golden.json")
	signal := full["signal"].(map[string]any)
	type_ := signal["type"].(string)
	category := signal["category"].(string)
	if !strings.HasPrefix(type_, category+".") {
		t.Fatalf("signal.type %q does not start with category %q", type_, category)
	}
	if full["event_type"] != "security_signal."+type_ {
		t.Fatalf("event_type %q is not security_signal.%s", full["event_type"], type_)
	}
}

// chain.status (E4.8a, issue 2395): an event validates with and without it,
// with either value the relay writes, and a value outside the pattern is
// refused, so a receiver can rely on the two forms.
func TestChainStatusValidatesWithAndWithout(t *testing.T) {
	schema := compileSchema(t)
	without := loadSignalFixture(t, "security_signal_minimal.golden.json")
	if _, ok := without["chain"].(map[string]any)["status"]; ok {
		t.Fatal("the minimal fixture already carries chain.status")
	}
	if err := validate(t, schema, without); err != nil {
		t.Fatalf("an event without chain.status was refused: %v", err)
	}
	for _, status := range []string{"broken_since=1", "broken_since=42", "unverifiable_since=7"} {
		with := loadSignalFixture(t, "security_signal_minimal.golden.json")
		with["chain"].(map[string]any)["status"] = status
		if err := validate(t, schema, with); err != nil {
			t.Fatalf("chain.status %q was refused: %v", status, err)
		}
	}
	for _, status := range []string{"", "ok", "intact", "broken_since=0", "broken_since=", "broken_since=x", "unverifiable", "broken_since=3 "} {
		bad := loadSignalFixture(t, "security_signal_minimal.golden.json")
		bad["chain"].(map[string]any)["status"] = status
		if err := validate(t, schema, bad); err == nil {
			t.Fatalf("chain.status %q was accepted", status)
		}
	}
	// The Go envelope writes the field only when set, so an event of an
	// intact chain carries none.
	raw, err := json.Marshal(Event{Chain: &Chain{Partition: "0", Sequence: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"status"`) {
		t.Fatalf("an unmarked chain serialised a status: %s", raw)
	}
	security := FromAuditRow(AuditRow{ID: 9, EventType: "api", Action: "GET /x", Timestamp: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)})
	security.Chain = &Chain{Partition: "0", Sequence: 2, PrevHash: strings.Repeat("a", 64), Hash: strings.Repeat("b", 64), Status: "broken_since=2"}
	if err := validate(t, schema, security); err != nil {
		t.Fatalf("an admin_audit event with chain.status was refused: %v", err)
	}
}

// ── Personal fields (ADR-0058 decision 7, E0.13 issue 2340) ──────────────────
//
// A property of the envelope that can identify a person carries
// "x-personal": true. The data protection page
// (apps/elitea-docs/src/content/docs/console/enterprise-controls/data-protection.mdx)
// lists every marked property with the control that limits it, and its docs
// test reads the list from the schema, so the marker is the contract between
// the two. These rules are the test's own: they decide which properties must
// carry the marker, so a new property that names a person cannot be added
// without it.

// personalSchemaPaths are the envelope paths that identify a person
// although their name alone does not say so.
var personalSchemaPaths = map[string]string{
	"tenant.project_id":           "a personal project identifies its owner",
	"actor.id":                    "a user id or a principal reference",
	"actor.chain":                 "the actor chain holds user references",
	"target.id":                   "a target of type user is a person",
	"target.name":                 "a target's name can be a person's name or account",
	"correlation.correlation_id":  "the run (execution) id",
	"signal.provenance.author":    "the author's subject surrogate",
	"signal.dedup_key":            "a keyed tag that includes the subject surrogate",
	"signal.folded":               "run and conversation ids of folded signals",
	"details.retrieval.query":     "free text a person or an agent asked",
	"correlation.conversation_id": "the conversation id",
	"details.acknowledged_by":     "who re-anchored a chain: a user id or a pseudonym",
	"signal.evidence.excerpt":     "masked step content around a finding (the excerpt level)",
}

// personalNamePattern matches property names that identify a person
// wherever they appear: user, run, execution, invocation and conversation
// ids, an email, an author, a client address or a client key.
var personalNamePattern = regexp.MustCompile(`^(?:[a-z0-9]+_)*(?:user_id|run_id|execution_id|invocation_id|conversation_id|email|author|address|ip|client_key)$`)

// schemaProperty is one property of the envelope at its dotted path.
type schemaProperty struct {
	path   string
	name   string
	schema map[string]any
}

// envelopeProperties walks the schema as an event is shaped: properties
// nest, `$ref` into `$defs` is followed (so `details.elevation.user_id` is
// found under its envelope path), and allOf/anyOf/oneOf/if/then/else and
// array items add no path segment. `$defs` is reached only through a
// `$ref`.
func envelopeProperties(t *testing.T, root map[string]any) []schemaProperty {
	t.Helper()
	defs, _ := root["$defs"].(map[string]any)
	var out []schemaProperty
	seen := map[string]bool{}
	var walk func(node map[string]any, path string, depth int)
	walk = func(node map[string]any, path string, depth int) {
		if depth > 32 {
			t.Fatalf("the schema walk at %q is too deep: a $ref cycle?", path)
		}
		if ref, ok := node["$ref"].(string); ok {
			name, found := strings.CutPrefix(ref, "#/$defs/")
			def, _ := defs[name].(map[string]any)
			if !found || def == nil {
				t.Fatalf("%s: unresolved $ref %q", path, ref)
			}
			walk(def, path, depth+1)
		}
		if props, ok := node["properties"].(map[string]any); ok {
			for name, raw := range props {
				child, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				childPath := name
				if path != "" {
					childPath = path + "." + name
				}
				key := childPath + "\x00" + fmt.Sprint(child)
				if !seen[key] {
					seen[key] = true
					out = append(out, schemaProperty{path: childPath, name: name, schema: child})
				}
				walk(child, childPath, depth+1)
			}
		}
		for _, key := range []string{"items", "if", "then", "else", "not"} {
			if child, ok := node[key].(map[string]any); ok {
				walk(child, path, depth+1)
			}
		}
		for _, key := range []string{"allOf", "anyOf", "oneOf"} {
			if list, ok := node[key].([]any); ok {
				for _, raw := range list {
					if child, ok := raw.(map[string]any); ok {
						walk(child, path, depth+1)
					}
				}
			}
		}
	}
	walk(root, "", 0)
	return out
}

func loadSchemaDocument(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestEveryPersonalPropertyCarriesTheMarker(t *testing.T) {
	properties := envelopeProperties(t, loadSchemaDocument(t))
	if len(properties) < 100 {
		t.Fatalf("the walk found %d properties: did it stop following $ref?", len(properties))
	}
	found := map[string]bool{}
	for _, p := range properties {
		marker, has := p.schema["x-personal"]
		if has && marker != true {
			t.Errorf("%s: x-personal is %v; mark a personal property with true and leave the others unmarked", p.path, marker)
		}
		_, listed := personalSchemaPaths[p.path]
		if listed {
			found[p.path] = true
		}
		if (listed || personalNamePattern.MatchString(p.name)) && marker != true {
			t.Errorf("%s can identify a person but has no \"x-personal\": true", p.path)
		}
	}
	for path, why := range personalSchemaPaths {
		if !found[path] {
			t.Errorf("%s (%s) is not in the schema any more: update personalSchemaPaths and the data protection page", path, why)
		}
	}
}

// The marker is an annotation: the golden events still validate and the
// schema still compiles (signalFixtureNames above and the source fixtures
// of event_test.go run on the same schema file).
func TestTheMarkedSchemaStillValidatesTheGoldenEvents(t *testing.T) {
	schema := compileSchema(t)
	for _, name := range signalFixtureNames {
		if err := validate(t, schema, loadSignalFixture(t, name)); err != nil {
			t.Errorf("%s does not validate against the marked schema: %v", name, err)
		}
	}
	marked := 0
	for _, p := range envelopeProperties(t, loadSchemaDocument(t)) {
		if p.schema["x-personal"] == true {
			marked++
		}
	}
	if marked < len(personalSchemaPaths) {
		t.Errorf("%d properties are marked personal, fewer than the %d listed paths", marked, len(personalSchemaPaths))
	}
}

// The schema accepts signal.evidence.excerpt up to 256 characters
// (characters, not bytes: 256 two-byte characters pass) (ADR-0058 E7.2c).
func TestSignalExcerptAccepted(t *testing.T) {
	schema := compileSchema(t)
	for name, excerpt := range map[string]string{
		"ascii":     strings.Repeat("a", 256),
		"multibyte": strings.Repeat("ж", 256),
	} {
		v := loadSignalFixture(t, "security_signal_full.golden.json")
		v["signal"].(map[string]any)["evidence"] = map[string]any{"ref": "r", "excerpt": excerpt}
		if err := validate(t, schema, v); err != nil {
			t.Errorf("%s: the schema refused a 256-character excerpt: %v", name, err)
		}
	}
}
