package securitysignal_test

// One golden signal event per registry type and severity row, built from the
// registry and validated against the elitea.audit.v1 schema. The fixtures
// are generated here, not stored. An external test package: auditexport
// maps the ledger to the envelope, so it may import securitysignal, never
// the other way round.

import (
	"bytes"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const schemaPath = "../../../../libs/jsonschema/audit/v2/event.schema.json"

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource("https://schemas.elitea.ai/audit/v2/event.schema.json", doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("https://schemas.elitea.ai/audit/v2/event.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func validate(t *testing.T, schema *jsonschema.Schema, v any) error {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return schema.Validate(doc)
}

// toEnvelopeSignal moves the ledger's signal object into the envelope's
// type through JSON, so a field the schema does not know fails here.
func toEnvelopeSignal(t *testing.T, s securitysignal.Signal) *auditexport.Signal {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var out auditexport.Signal
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("the ledger signal has a field the envelope does not: %v", err)
	}
	return &out
}

func goldenEvent(t *testing.T, typ securitysignal.Type, row securitysignal.SeverityRow, n int) auditexport.Event {
	t.Helper()
	value := row.Value
	if typ.Attribute != nil && value == securitysignal.AnyValue {
		value = anyRowValue(typ, row.Disposition)
	}
	severity, err := securitysignal.Builtin().DefaultSeverity(typ.Name, row.Disposition, value)
	if err != nil {
		t.Fatal(err)
	}
	project := objectids.ProjectIDFromTestNumber(7)
	if typ.Category() == "platform" {
		project = objectids.ProjectID{}
	}
	signal := securitysignal.Signal{
		Type: typ.Name, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: typ.Category(),
		Severity: severity, DefaultSeverity: severity, Disposition: row.Disposition,
		Attribution: "resolved", Origin: "server",
	}
	if typ.Attribute != nil {
		signal.Labels = []string{typ.Attribute.Name + ":" + value}
	}
	event := auditexport.Event{
		Schema:    auditexport.SchemaVersion,
		EventID:   "0192f0c1-7b6e-7c3a-8f00-" + padID(n),
		Time:      time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC).Format(time.RFC3339Nano),
		Source:    auditexport.SourceSecuritySignal,
		EventType: "security_signal." + typ.Name,
		Signal:    toEnvelopeSignal(t, signal),
		Tenant:    testTenant(project),
		Actor:     auditexport.Actor{Type: "user", ID: "7f9b1a2c-3e4f-5a6b-7c8d-9e0f1a2b3c4d", Role: "affected"},
		Action:    typ.Name,
		Outcome:   auditexport.OutcomeDeny,
		Details:   map[string]any{},
	}
	if typ.Name != "platform.sink_test" {
		// The sink test event is in no chain (ADR-0058 decision 1).
		event.Chain = &auditexport.Chain{
			Partition: securitysignal.PartitionFor(project), Sequence: int64(n),
			PrevHash: "0000000000000000000000000000000000000000000000000000000000000000",
			Hash:     "2222222222222222222222222222222222222222222222222222222222222222",
		}
	}
	return event
}

func padID(n int) string {
	const digits = "000000000000"
	s := []byte(digits)
	for i := len(s) - 1; n > 0 && i >= 0; i-- {
		s[i] = byte('0' + n%10)
		n /= 10
	}
	return string(s)
}

func TestGoldenEventPerTypeValidatesAgainstTheSchema(t *testing.T) {
	schema := compileSchema(t)
	n := 0
	for _, typ := range securitysignal.Builtin().Types() {
		for _, row := range typ.Severity {
			n++
			event := goldenEvent(t, typ, row, n)
			if err := validate(t, schema, event); err != nil {
				t.Errorf("%s %s/%q: the golden event does not validate: %v", typ.Name, row.Disposition, row.Value, err)
			}
		}
	}
	if n < len(securitysignal.Builtin().Types()) {
		t.Fatalf("%d golden events for %d types", n, len(securitysignal.Builtin().Types()))
	}
}

func TestEveryLedgerSignalFieldIsAnEnvelopeField(t *testing.T) {
	schema := compileSchema(t)
	yes, no, zero, one := true, false, 0, 1
	full := securitysignal.Signal{
		Type: "content.prompt_injection", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content",
		Severity: securitysignal.SeverityHigh, DefaultSeverity: securitysignal.SeverityHigh,
		Confidence: securitysignal.ConfidenceMedium, Disposition: securitysignal.DispositionBlocked,
		Detector:    &securitysignal.SignalDetector{Component: "gateway-guardrail", Name: "prompt-injection", Type: "classifier"},
		Provenance:  &securitysignal.SignalProvenance{Kind: "tool_result", Toolkit: "web", MCPServer: "m", DocumentID: "d", URLHost: "example.com", Author: "7f9b1a2c-3e4f-5a6b-7c8d-9e0f1a2b3c4d", SelfSupplied: &no, Digest: "k1:abcd", Claimed: &yes},
		Locator:     &securitysignal.SignalLocator{StepRef: "s", PartIndex: &zero, ByteStart: &zero, ByteEnd: &one},
		Attribution: "resolved", Labels: []string{"reason:injection"}, Count: 2,
		FirstSeen: "2026-12-02T09:29:00Z", LastSeen: "2026-12-02T09:30:00Z",
		Folded:   []string{"0192f0c1-7b6e-7c3a-8f00-000000000012"},
		DedupKey: "k1:abcd", Origin: "server",
		Evidence: &securitysignal.SignalEvidence{Digest: "abcd", Ref: "ref"},
	}
	project := objectids.ProjectIDFromTestNumber(3)
	event := auditexport.Event{
		Schema: auditexport.SchemaVersion, EventID: "0192f0c1-7b6e-7c3a-8f00-000000000010",
		Time: "2026-12-02T09:30:00Z", Source: auditexport.SourceSecuritySignal,
		EventType: "security_signal.content.prompt_injection", Signal: toEnvelopeSignal(t, full),
		Tenant: testTenant(project),
		Actor:  auditexport.Actor{Type: "user", ID: "7f9b1a2c-3e4f-5a6b-7c8d-9e0f1a2b3c4d", Role: "affected"},
		Action: "content.prompt_injection", Outcome: auditexport.OutcomeDeny,
		Chain: &auditexport.Chain{Partition: securitysignal.PartitionFor(objectids.ProjectIDFromTestNumber(3)), Sequence: 1,
			PrevHash: "0000000000000000000000000000000000000000000000000000000000000000",
			Hash:     "2222222222222222222222222222222222222222222222222222222222222222"},
		Details: map[string]any{},
	}
	if err := validate(t, schema, event); err != nil {
		t.Fatalf("a fully populated ledger signal does not validate as an envelope signal: %v", err)
	}
}

// anyRowValue is a value an event of the AnyValue row of disposition can
// carry: "other" for an open attribute, else a value of the closed set with
// no row of its own (resource.suspended's start: manual).
func anyRowValue(typ securitysignal.Type, disposition securitysignal.Disposition) string {
	for _, v := range typ.Attribute.Values {
		if !slices.ContainsFunc(typ.Severity, func(r securitysignal.SeverityRow) bool {
			return r.Disposition == disposition && r.Value == v
		}) {
			return v
		}
	}
	return "other"
}
