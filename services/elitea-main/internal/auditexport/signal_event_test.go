package auditexport

// The mapping of a ledger row to the elitea.audit.v1 envelope (ADR-0058
// E0.8a, issue 2335).

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const goldenSurrogate = "7f9b1a2c-3e4f-5a6b-7c8d-9e0f1a2b3c4d"

// goldenRow is a ledger row as the appender stores it: every optional
// signal field set.
func goldenRow(t *testing.T, mutate func(*securitysignal.Canonical)) SignalRow {
	t.Helper()
	confidence := securitysignal.Confidence("medium")
	part, start, end := 0, 10, 42
	selfSupplied, claimed := false, false
	c := securitysignal.Canonical{
		Form: securitysignal.CanonicalForm, Partition: "00000000-0000-0000-0000-000000000003", Epoch: 1, PartitionSeq: 5,
		EventID: "0192f0c1-7b6e-7c3a-8f00-000000000010", Time: "2026-11-25T09:30:00Z", ProjectGUID: "00000000-0000-0000-0000-000000000003",
		Actor:  securitysignal.Actor{Type: "user", ID: goldenSurrogate, Role: "affected"},
		Target: &securitysignal.Target{Type: "application", ID: "42", ReleaseID: "8"},
		Correlation: &securitysignal.Correlation{
			CorrelationID: "exec-3", ConversationID: "0192f0c1-7b6e-7c3a-8f00-000000000011",
			TraceID: "00f067aa0ba90281235de2e4a4d5a72c",
		},
		ClientKeyDigest: "k1:" + strings.Repeat("ab", 32),
		Signal: securitysignal.Signal{
			Type: "content.prompt_injection", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content",
			Severity: securitysignal.SeverityHigh, DefaultSeverity: securitysignal.SeverityHigh,
			Confidence: confidence, Disposition: securitysignal.DispositionBlocked,
			Detector: &securitysignal.SignalDetector{Component: "gateway-guardrail", Name: "prompt-injection", Type: "classifier"},
			Provenance: &securitysignal.SignalProvenance{
				Kind: "tool_result", Toolkit: "web_search", MCPServer: "brave-search", Author: goldenSurrogate,
				SelfSupplied: &selfSupplied, Digest: strings.Repeat("9b", 32), Claimed: &claimed,
			},
			Locator:     &securitysignal.SignalLocator{StepRef: "step-1", PartIndex: &part, ByteStart: &start, ByteEnd: &end},
			Attribution: "resolved", Labels: []string{"reason:injection"}, Count: 1,
			FirstSeen: "2026-11-25T09:29:00Z", LastSeen: "2026-11-25T09:30:00Z",
			Folded:   []string{"0192f0c1-7b6e-7c3a-8f00-000000000012"},
			DedupKey: strings.Repeat("a1", 32), Origin: "server",
			Evidence: &securitysignal.SignalEvidence{Digest: strings.Repeat("01", 32), Ref: "object-storage://artifacts/0123"},
		},
	}
	if mutate != nil {
		mutate(&c)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	prev, hash := make([]byte, 32), make([]byte, 32)
	for i := range hash {
		prev[i], hash[i] = 0x11, 0x22
	}
	return SignalRow{ID: 77, Canonical: raw, PrevHash: prev, Hash: hash}
}

func TestSignalRowMapsToAValidEnvelope(t *testing.T) {
	schema := compileSchema(t)
	row := goldenRow(t, nil)
	event, err := FromSignalRow(row)
	if err != nil {
		t.Fatal(err)
	}
	seq := int64(7)
	event.DeliverySeq = &seq
	if err := validate(t, schema, event); err != nil {
		t.Fatalf("mapped golden row does not validate: %v", err)
	}
	if event.Source != SourceSecuritySignal || event.EventType != "security_signal.content.prompt_injection" ||
		event.Action != "content.prompt_injection" || event.Outcome != OutcomeDeny {
		t.Fatalf("envelope head = %+v", event)
	}
	if event.Chain == nil || event.Chain.Partition != "00000000-0000-0000-0000-000000000003" || event.Chain.Sequence != 5 ||
		event.Chain.Hash != hex.EncodeToString(row.Hash) || event.Chain.PrevHash != hex.EncodeToString(row.PrevHash) {
		t.Fatalf("chain = %+v", event.Chain)
	}
	if event.Tenant.ProjectID == nil || *event.Tenant.ProjectID != objectids.ProjectIDFromTestNumber(3) || event.Ref() != "security_signal:77" {
		t.Fatalf("tenant %v ref %q", event.Tenant.ProjectID, event.Ref())
	}
	if event.Signal == nil || event.Signal.Locator == nil || event.Signal.Provenance == nil ||
		event.Signal.Provenance.Author != goldenSurrogate || len(event.Signal.Folded) != 1 {
		t.Fatalf("signal = %+v", event.Signal)
	}
	// The chained keyed digest of the client key has no envelope field, and
	// the clear client key is not part of a SignalRow at all.
	raw, _ := json.Marshal(event)
	if strings.Contains(string(raw), "client_key") || strings.Contains(string(raw), strings.Repeat("ab", 32)) {
		t.Fatalf("the envelope carries the client key digest: %s", raw)
	}
}

// The minimal row: a platform signal with no subject.
func TestMinimalSignalRowMapsToAValidEnvelope(t *testing.T) {
	schema := compileSchema(t)
	row := goldenRow(t, func(c *securitysignal.Canonical) {
		c.Partition, c.ProjectGUID, c.PartitionSeq = securitysignal.PlatformPartition, securitysignal.PlatformPartition, 1
		c.Actor = securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"}
		c.Target, c.Correlation, c.ClientKeyDigest = nil, nil, ""
		c.Signal = securitysignal.Signal{
			Type: "platform.export_degraded", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "platform",
			Severity: securitysignal.SeverityHigh, Disposition: securitysignal.DispositionObserved,
		}
	})
	event, err := FromSignalRow(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := validate(t, schema, event); err != nil {
		t.Fatalf("mapped minimal row does not validate: %v", err)
	}
	if event.Outcome != OutcomeUnknown || event.Target != nil || event.Correlation != nil ||
		event.Tenant.ProjectID != nil {
		t.Fatalf("event = %+v", event)
	}
}

func TestMalformedSignalRowsAreRefused(t *testing.T) {
	for name, row := range map[string]SignalRow{
		"not json":     {ID: 1, Canonical: []byte("{"), PrevHash: make([]byte, 32), Hash: make([]byte, 32)},
		"another form": goldenRow(t, func(c *securitysignal.Canonical) { c.Form = "other" }),
		"short hash":   func() SignalRow { r := goldenRow(t, nil); r.Hash = r.Hash[:4]; return r }(),
	} {
		if _, err := FromSignalRow(row); err == nil {
			t.Errorf("%s: mapped", name)
		}
	}
}

func TestSignalOutcomeCoversEveryDisposition(t *testing.T) {
	want := map[securitysignal.Disposition]string{
		securitysignal.DispositionBlocked: OutcomeDeny, securitysignal.DispositionRejected: OutcomeDeny,
		securitysignal.DispositionThrottled: OutcomeDeny, securitysignal.DispositionSuspended: OutcomeDeny,
		securitysignal.DispositionErrorClosed: OutcomeDeny, securitysignal.DispositionApprovalRequired: OutcomeDeny,
		securitysignal.DispositionMasked: OutcomeAllow, securitysignal.DispositionFlagged: OutcomeAllow,
		securitysignal.DispositionWarned: OutcomeAllow, securitysignal.DispositionErrorOpen: OutcomeAllow,
		securitysignal.DispositionObserved: OutcomeUnknown, "": OutcomeUnknown,
	}
	for d, outcome := range want {
		if got := SignalOutcome(d); got != outcome {
			t.Errorf("SignalOutcome(%q) = %q, want %q", d, got, outcome)
		}
	}
}

// subjectRows answers the subject lookup of securitysignal.Resolve: a
// surrogate maps to (user id, erasure pending), or to no row (erased, or
// never issued).
type subjectRows struct {
	subjects map[string]subjectRow
	fail     error
	lookups  int
}

type subjectRow struct {
	userID  objectids.UserID
	pending bool
}

type scanRow struct {
	values []any
	err    error
}

func (r scanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, v := range r.values {
		switch d := dest[i].(type) {
		case *objectids.UserID:
			*d = v.(objectids.UserID)
		case *bool:
			*d = v.(bool)
		}
	}
	return nil
}

func (s *subjectRows) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	s.lookups++
	if s.fail != nil {
		return scanRow{err: s.fail}
	}
	row, ok := s.subjects[args[0].(string)]
	if !ok {
		return scanRow{err: pgx.ErrNoRows}
	}
	return scanRow{values: []any{row.userID, row.pending}}
}

// An identified sink gets the user id of a person actor; an erased subject
// (no mapping row) and an erasure-pending subject export no user id.
func TestSignalActorsResolveForExport(t *testing.T) {
	const (
		live    = "11111111-1111-4111-8111-111111111111"
		erased  = "22222222-2222-4222-8222-222222222222"
		pending = "33333333-3333-4333-8333-333333333333"
	)
	db := &subjectRows{subjects: map[string]subjectRow{
		live: {userID: objectids.UserIDFromTestNumber(41)}, pending: {userID: objectids.UserIDFromTestNumber(42), pending: true},
	}}
	actor := func(typ, id string) Event {
		row := goldenRow(t, func(c *securitysignal.Canonical) { c.Actor = securitysignal.Actor{Type: typ, ID: id, Role: "subject"} })
		e, err := FromSignalRow(row)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	events := []Event{
		actor("user", live), actor("principal", live), actor("user", erased), actor("user", pending),
		actor("agent", "42"), actor("system", "elitea-main"),
	}
	if err := resolveSignalActors(context.Background(), db, events); err != nil {
		t.Fatal(err)
	}
	want := []string{"00000000-0000-0000-0000-000000000041", "00000000-0000-0000-0000-000000000041", "unknown", "unknown", "42", "elitea-main"}
	for i, e := range events {
		if e.Actor.ID != want[i] {
			t.Errorf("event %d (%s): actor id %q, want %q", i, e.Actor.Type, e.Actor.ID, want[i])
		}
	}
	if db.lookups != 3 {
		t.Errorf("%d lookups, want one per distinct surrogate (3)", db.lookups)
	}
	schema := compileSchema(t)
	for _, e := range events {
		if err := validate(t, schema, e); err != nil {
			t.Errorf("resolved event does not validate: %v", err)
		}
	}
}

func TestSignalActorResolutionFailureFailsTheBatch(t *testing.T) {
	db := &subjectRows{fail: errors.New("connection reset")}
	e, err := FromSignalRow(goldenRow(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := resolveSignalActors(context.Background(), db, []Event{e}); err == nil {
		t.Fatal("a failed lookup must fail the batch, never export the surrogate as a user id")
	}
}

// FromSignalRow carries the row's clear client key as ClientAddress through
// securitysignal.ExportClientAddress: truncated or full by the row's form,
// only for an access.* type, and never in the envelope JSON.
func TestFromSignalRowCarriesTheClientAddress(t *testing.T) {
	access := func(c *securitysignal.Canonical) {
		c.Signal.Type, c.Signal.Category, c.Signal.Disposition = "access.authz_denied", "access", securitysignal.DispositionRejected
	}
	for _, tc := range []struct {
		name   string
		mutate func(*securitysignal.Canonical)
		key    string
		full   bool
		want   string
	}{
		{"truncated", access, "203.0.113.9", false, "203.0.113.0/24"},
		{"full", access, "203.0.113.9", true, "203.0.113.9"},
		{"no key", access, "", true, ""},
		{"not access", nil, "203.0.113.9", true, ""},
	} {
		row := goldenRow(t, tc.mutate)
		row.ClientKey, row.FullAddress = tc.key, tc.full
		e, err := FromSignalRow(row)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if e.Signal.ClientAddress != tc.want {
			t.Errorf("%s: ClientAddress %q, want %q", tc.name, e.Signal.ClientAddress, tc.want)
		}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "203.0.113") {
			t.Errorf("%s: the envelope holds the address: %s", tc.name, raw)
		}
	}
}
