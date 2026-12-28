package auditexport

// The pseudonymous identity mode (ADR-0058 E0.9a, issue 2336), asserted on
// the bytes the E0.19 webhook receiver records.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const (
	plantedEmail     = "planted.person@example.test"
	plantedSurrogate = "3f2b8c1e-7d4a-4e9b-a6c5-1d0e9f8a7b6c"
	plantedDedup     = "dk1:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	plantedEvidence  = "dk1:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	plantedProvDig   = "dk1:" + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	agentPrincipal   = "agent:binding-77"
)

var plantedUser = objectids.UserIDFromTestNumber(987654321)

var identityHookKey = SigningKey{ID: "id-1", Secret: []byte("identity-sink-secret-identity-sink-0"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

type fixedModes map[string]SinkIdentity

func (m fixedModes) SinkIdentity(_ context.Context, sink string) (SinkIdentity, error) {
	if id, ok := m[sink]; ok {
		return id, nil
	}
	return SinkIdentity{Mode: IdentityIdentified}, nil
}

type fixedPseudonymKeys map[string][]keys.SymmetricKey

func (k fixedPseudonymKeys) PseudonymKeys(sink string) ([]keys.SymmetricKey, error) {
	if v, ok := k[sink]; ok {
		return v, nil
	}
	return nil, keys.ErrKeyMissing
}

type fixedSubjects map[objectids.UserID]string

func (s fixedSubjects) Surrogates(_ context.Context, ids []objectids.UserID) (map[objectids.UserID]string, error) {
	out := map[objectids.UserID]string{}
	for _, id := range ids {
		if v, ok := s[id]; ok {
			out[id] = v
		}
	}
	return out, nil
}

func sinkKey(id, secret string) []keys.SymmetricKey {
	return []keys.SymmetricKey{{ID: id, Secret: []byte(strings.Repeat(secret, 32)), Created: time.Unix(1, 0)}}
}

// namedSink renames a sink, so two webhook sinks have their own record.
type namedSink struct {
	Sink
	name string
}

func (n namedSink) Name() string { return n.name }

// fourSources is one event of each source naming the planted person.
func fourSources() []Event {
	project := objectids.ProjectIDFromTestNumber(7)
	uid := plantedUser.String()
	return []Event{
		{
			Schema: SchemaVersion, EventID: "11111111-1111-4111-8111-111111111111", Time: "2026-12-06T10:00:00Z",
			Source: SourceSecurityAudit, EventType: "ai.elitea.security.v1.admin.elevation", Tenant: Tenant{ProjectID: &project},
			Actor:  Actor{Type: "principal", ID: "user:" + uid, Chain: []string{"user:" + uid, uid, agentPrincipal}},
			Action: "elevate", Target: &Target{Type: "user", ID: uid}, Outcome: OutcomeAllow,
			Correlation: &Correlation{CorrelationID: "corr-sec"},
			Chain:       &Chain{Partition: "7", Sequence: 1, PrevHash: strings.Repeat("0", 64), Hash: strings.Repeat("1", 64)},
			Details:     SecurityAuditDetails{Reasons: []string{}, Elevation: &ElevationDetails{Action: "start", Source: "console", UserID: plantedUser}},
			ref:         "security_audit:1",
		},
		{
			Schema: SchemaVersion, EventID: "22222222-2222-4222-8222-222222222222", Time: "2026-12-06T10:00:01Z",
			Source: SourceAdminAudit, EventType: "api", Tenant: Tenant{ProjectID: &project},
			Actor: Actor{Type: "user", ID: uid, Email: plantedEmail}, Action: "user.suspend",
			Target:      &Target{Type: "user", ID: uid, Name: plantedEmail},
			Outcome:     OutcomeSuccess,
			Correlation: &Correlation{TraceID: "trace-adm"},
			Chain:       &Chain{Partition: "0", Sequence: 2, PrevHash: strings.Repeat("1", 64), Hash: strings.Repeat("2", 64)},
			Details:     AdminAuditDetails{RowID: 2},
			ref:         "admin_audit:2",
		},
		{
			Schema: SchemaVersion, EventID: "33333333-3333-4333-8333-333333333333", Time: "2026-12-06T10:00:02Z",
			Source: SourceRunStep, EventType: "run_step.tool", Tenant: Tenant{ProjectID: &project},
			Actor: Actor{Type: "user", ID: uid}, Action: "tool", Outcome: OutcomeSuccess,
			Correlation: &Correlation{CorrelationID: "run-1"},
			Chain:       &Chain{Partition: "run:run-1", Sequence: 3, PrevHash: strings.Repeat("2", 64), Hash: strings.Repeat("3", 64)},
			Details:     map[string]any{"row_id": 3},
			ref:         "run_step:3",
		},
		{
			Schema: SchemaVersion, EventID: "44444444-4444-4444-8444-444444444444", Time: "2026-12-06T10:00:03Z",
			Source: SourceSecuritySignal, EventType: "security_signal.access.authz_denied", Tenant: Tenant{ProjectID: &project},
			// As the relay leaves it for an identified sink: the id resolved,
			// the surrogate kept aside.
			Actor:  Actor{Type: "user", ID: uid, Role: "subject", subject: plantedSurrogate},
			Action: "access.authz_denied", Target: &Target{Type: "user", ID: plantedSurrogate}, Outcome: OutcomeDeny,
			Signal: &Signal{
				Type: "access.authz_denied", TaxonomyVersion: "1.7.0", Category: "access", Severity: "low",
				DedupKey: plantedDedup, Folded: []string{"run-1"},
				Provenance:    &SignalProvenance{Kind: "attachment", Author: plantedSurrogate, Digest: plantedProvDig},
				Evidence:      &SignalEvidence{Digest: plantedEvidence},
				ClientAddress: "203.0.113.0/24",
			},
			Correlation: &Correlation{CorrelationID: "exec-1", ConversationID: "conv-1"},
			Chain:       &Chain{Partition: "7", Sequence: 4, PrevHash: strings.Repeat("3", 64), Hash: strings.Repeat("4", 64)},
			Details:     struct{}{},
			ref:         "security_signal:4",
		},
	}
}

type identityHarness struct {
	receivers map[string]*exporttest.WebhookReceiver
	fanout    Fanout
}

// newIdentityHarness builds one webhook sink per name, each to its own
// receiver, behind the identity sink with the given modes and keys.
func newIdentityHarness(t *testing.T, modes fixedModes, pk fixedPseudonymKeys, names ...string) *identityHarness {
	t.Helper()
	h := &identityHarness{receivers: map[string]*exporttest.WebhookReceiver{}}
	subjects := fixedSubjects{plantedUser: plantedSurrogate}
	for _, name := range names {
		recv := exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: identityHookKey.ID, Secret: identityHookKey.Secret, Created: identityHookKey.Created})
		h.receivers[name] = recv
		raw := namedSink{Sink: newTestWebhook(t, recv.URL(), fixedKeys(identityHookKey), nil), name: name}
		h.fanout = append(h.fanout, NewIdentitySink(raw, name, modes, pk, subjects))
	}
	return h
}

// receivedEvents are the envelopes one receiver recorded, by event id.
func receivedEvents(t *testing.T, recv *exporttest.WebhookReceiver) (map[string]map[string]any, []byte) {
	t.Helper()
	out := map[string]map[string]any{}
	var all []byte
	for _, body := range recv.AllBodies() {
		all = append(all, body...)
		var batch struct {
			Events []map[string]any `json:"events"`
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			t.Fatalf("decode a webhook batch: %v", err)
		}
		for _, e := range batch.Events {
			out[e["event_id"].(string)] = e
		}
	}
	return out, all
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[p]
	}
	return cur
}

func TestPseudonymousPayloadHoldsNoUserIDAndNoEmail(t *testing.T) {
	h := newIdentityHarness(t, fixedModes{"pseudo": {Mode: IdentityPseudonymous}}, fixedPseudonymKeys{"pseudo": sinkKey("pk1", "p")}, "pseudo")
	events := fourSources()
	if err := h.fanout.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	got, raw := receivedEvents(t, h.receivers["pseudo"])
	if len(got) != 4 {
		t.Fatalf("received %d events, want 4", len(got))
	}
	for _, needle := range []string{plantedUser.String(), plantedEmail, plantedSurrogate, agentPrincipal} {
		if bytes.Contains(raw, []byte(needle)) {
			t.Errorf("the pseudonymous payload holds %q", needle)
		}
	}
	// Each source by itself, so a source that sent nothing cannot pass.
	for _, e := range events {
		b, err := json.Marshal(got[e.EventID])
		if err != nil || got[e.EventID] == nil {
			t.Fatalf("%s: not received", e.Source)
		}
		if bytes.Contains(b, []byte(plantedUser.String())) || bytes.Contains(b, []byte(plantedEmail)) {
			t.Errorf("%s: payload names the person: %s", e.Source, b)
		}
	}
}

func TestOnePseudonymPerSinkAcrossTheFourSources(t *testing.T) {
	modes := fixedModes{"pseudo_a": {Mode: IdentityPseudonymous}, "pseudo_b": {Mode: IdentityPseudonymous}}
	pk := fixedPseudonymKeys{"pseudo_a": sinkKey("ka", "a"), "pseudo_b": sinkKey("kb", "b")}
	h := newIdentityHarness(t, modes, pk, "pseudo_a", "pseudo_b")
	events := fourSources()
	if err := h.fanout.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	pseudonyms := map[string]string{}
	for _, name := range []string{"pseudo_a", "pseudo_b"} {
		got, _ := receivedEvents(t, h.receivers[name])
		ids := map[string]bool{}
		for _, e := range events {
			id, _ := dig(got[e.EventID], "actor", "id").(string)
			ids[id] = true
		}
		// Same person, same pseudonym, in all four sources; and the
		// security audit chain, the user targets and the author agree.
		sec := got[events[0].EventID]
		chain, _ := dig(sec, "actor", "chain").([]any)
		ids[chain[0].(string)], ids[chain[1].(string)] = true, true
		ids[dig(sec, "target", "id").(string)] = true
		ids[dig(got[events[1].EventID], "target", "id").(string)] = true
		sig := got[events[3].EventID]
		ids[dig(sig, "target", "id").(string)] = true
		ids[dig(sig, "signal", "provenance", "author").(string)] = true
		if len(ids) != 1 {
			t.Fatalf("%s: %d distinct pseudonyms for one person: %v", name, len(ids), ids)
		}
		for id := range ids {
			if id == "unknown" || id == "" {
				t.Fatalf("%s: person not pseudonymised: %q", name, id)
			}
			pseudonyms[name] = id
		}
		if chain[2].(string) == agentPrincipal || chain[2].(string) == pseudonyms[name] {
			t.Errorf("%s: the agent principal %q is not keyed as a string", name, chain[2])
		}
		if dig(sec, "details", "elevation", "user_id") != nil {
			t.Errorf("%s: details.elevation.user_id was sent", name)
		}
	}
	if pseudonyms["pseudo_a"] == pseudonyms["pseudo_b"] {
		t.Fatalf("two sinks share the pseudonym %s", pseudonyms["pseudo_a"])
	}
	if !strings.HasPrefix(pseudonyms["pseudo_a"], "ka:") || !strings.HasPrefix(pseudonyms["pseudo_b"], "kb:") {
		t.Fatalf("pseudonyms do not carry their key id: %v", pseudonyms)
	}
}

func TestSignalDigestsAreRekeyedPerSinkAndJoinKeysStay(t *testing.T) {
	modes := fixedModes{"pseudo_a": {Mode: IdentityPseudonymous}, "pseudo_b": {Mode: IdentityPseudonymous}}
	pk := fixedPseudonymKeys{"pseudo_a": sinkKey("ka", "a"), "pseudo_b": sinkKey("kb", "b")}
	h := newIdentityHarness(t, modes, pk, "pseudo_a", "pseudo_b")
	events := fourSources()
	if err := h.fanout.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	type digests struct{ dedup, evidence, provenance string }
	per := map[string]digests{}
	for _, name := range []string{"pseudo_a", "pseudo_b"} {
		got, raw := receivedEvents(t, h.receivers[name])
		for _, ledger := range []string{plantedDedup, plantedEvidence, plantedProvDig} {
			if bytes.Contains(raw, []byte(ledger[4:])) {
				t.Errorf("%s: the ledger value %s was sent", name, ledger)
			}
		}
		sig := got[events[3].EventID]
		per[name] = digests{
			dedup:      dig(sig, "signal", "dedup_key").(string),
			evidence:   dig(sig, "signal", "evidence", "digest").(string),
			provenance: dig(sig, "signal", "provenance", "digest").(string),
		}
		// The join keys are unchanged.
		for _, e := range events {
			r := got[e.EventID]
			if r == nil {
				t.Fatalf("%s: %s not received", name, e.EventID)
			}
			if dig(r, "chain", "hash") != e.Chain.Hash {
				t.Errorf("%s: chain.hash changed", name)
			}
			if e.Correlation.CorrelationID != "" && dig(r, "correlation", "correlation_id") != e.Correlation.CorrelationID {
				t.Errorf("%s: correlation_id changed", name)
			}
			if e.Correlation.TraceID != "" && dig(r, "correlation", "trace_id") != e.Correlation.TraceID {
				t.Errorf("%s: trace_id changed", name)
			}
		}
		if dig(sig, "correlation", "conversation_id") != "conv-1" {
			t.Errorf("%s: conversation_id changed", name)
		}
		if folded, _ := dig(sig, "signal", "folded").([]any); len(folded) != 1 || folded[0] != "run-1" {
			t.Errorf("%s: folded ids changed: %v", name, folded)
		}
	}
	a, b := per["pseudo_a"], per["pseudo_b"]
	if a.dedup == b.dedup || a.evidence == b.evidence || a.provenance == b.provenance {
		t.Fatalf("a digest is the same on two pseudonymous sinks: %+v %+v", a, b)
	}
	for _, d := range []digests{a, b} {
		if d.dedup == plantedDedup || d.evidence == plantedEvidence || d.provenance == plantedProvDig {
			t.Fatalf("a digest equals the ledger value: %+v", d)
		}
	}
}

func TestPseudonymousSinkWithoutKeySendsNothing(t *testing.T) {
	modes := fixedModes{"pseudo": {Mode: IdentityPseudonymous}}
	h := newIdentityHarness(t, modes, fixedPseudonymKeys{}, "ident", "pseudo")
	events := fourSources()
	before, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	err = h.fanout.Send(context.Background(), events)
	if !errors.Is(err, ErrPseudonymKeyUnavailable) {
		t.Fatalf("Send = %v, want ErrPseudonymKeyUnavailable", err)
	}
	if n := h.receivers["pseudo"].Requests(); n != 0 {
		t.Fatalf("the keyless pseudonymous sink made %d requests", n)
	}
	// The identified sink in the same fanout got the shared events,
	// unchanged, with the person named.
	got, raw := receivedEvents(t, h.receivers["ident"])
	if len(got) != 4 || !bytes.Contains(raw, []byte(plantedEmail)) {
		t.Fatalf("the identified sink received %d events", len(got))
	}
	after, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("the shared events were changed")
	}
	if events[3].Actor.subject != plantedSurrogate || events[3].Signal.ClientAddress == "" {
		t.Fatal("the shared signal event was changed")
	}
}

func TestPinnedKeyIDMissingSendsNothing(t *testing.T) {
	modes := fixedModes{"pseudo": {Mode: IdentityPseudonymous, KeyID: "gone"}}
	h := newIdentityHarness(t, modes, fixedPseudonymKeys{"pseudo": sinkKey("pk1", "p")}, "pseudo")
	if err := h.fanout.Send(context.Background(), fourSources()); !errors.Is(err, ErrPseudonymKeyUnavailable) {
		t.Fatalf("Send = %v, want ErrPseudonymKeyUnavailable", err)
	}
	if n := h.receivers["pseudo"].Requests(); n != 0 {
		t.Fatalf("made %d requests", n)
	}
}

func TestPseudonymousSharedEventsUnchanged(t *testing.T) {
	modes := fixedModes{"pseudo": {Mode: IdentityPseudonymous}}
	h := newIdentityHarness(t, modes, fixedPseudonymKeys{"pseudo": sinkKey("pk1", "p")}, "ident", "pseudo")
	events := fourSources()
	before, _ := json.Marshal(events)
	if err := h.fanout.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(events)
	if !bytes.Equal(before, after) {
		t.Fatal("a pseudonymous sink changed the shared events")
	}
	_, raw := receivedEvents(t, h.receivers["ident"])
	if !bytes.Contains(raw, []byte(plantedEmail)) {
		t.Fatal("the identified sink lost the email")
	}
}

// TestPseudonymousSinkDropsEveryAuditTargetName: an audit target of any
// type can be named after a person (a device, a token, a group), so a
// pseudonymous sink drops the name and keeps the type and id.
func TestPseudonymousSinkDropsEveryAuditTargetName(t *testing.T) {
	const deviceName = "Planted Person's iPhone"
	project := objectids.ProjectIDFromTestNumber(7)
	var events []Event
	for i, src := range []Source{SourceAdminAudit, SourceSecurityAudit, SourceRunStep} {
		events = append(events, Event{
			Schema: SchemaVersion, EventID: fmt.Sprintf("5555555%d-5555-4555-8555-555555555555", i), Time: "2026-12-06T10:00:00Z",
			Source: src, EventType: "api", Tenant: Tenant{ProjectID: &project},
			Actor: Actor{Type: "system", ID: "operator"}, Action: "device.revoke",
			Target:  &Target{Type: "native_device", ID: "dev-1", Name: deviceName},
			Outcome: OutcomeSuccess,
			Chain:   &Chain{Partition: "0", Sequence: int64(i + 1), PrevHash: strings.Repeat("0", 64), Hash: strings.Repeat("1", 64)},
			Details: struct{}{},
			ref:     fmt.Sprintf("%s:%d", src, i+1),
		})
	}
	h := newIdentityHarness(t, fixedModes{"pseudo": {Mode: IdentityPseudonymous}}, fixedPseudonymKeys{"pseudo": sinkKey("pk1", "p")}, "ident", "pseudo")
	if err := h.fanout.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	got, raw := receivedEvents(t, h.receivers["pseudo"])
	if bytes.Contains(raw, []byte("Planted Person")) {
		t.Fatal("the pseudonymous payload holds a target name")
	}
	for _, e := range events {
		if dig(got[e.EventID], "target", "id") != "dev-1" || dig(got[e.EventID], "target", "type") != "native_device" {
			t.Errorf("%s: target lost its type or id: %v", e.Source, got[e.EventID]["target"])
		}
	}
	if _, raw := receivedEvents(t, h.receivers["ident"]); !bytes.Contains(raw, []byte("Planted Person")) {
		t.Fatal("the identified sink lost the target name")
	}
}

// TestElevationUserIsNotResolved: the elevation's user id is dropped, so
// the export asks for no surrogate for it (none is created).
func TestElevationUserIsNotResolved(t *testing.T) {
	e := Event{Source: SourceSecurityAudit, Actor: Actor{Type: "principal", ID: agentPrincipal},
		Details: SecurityAuditDetails{Elevation: &ElevationDetails{Action: "start", UserID: plantedUser}}}
	if ids := usersOf([]Event{e}); len(ids) != 0 {
		t.Fatalf("usersOf = %v, want none", ids)
	}
}

func TestUnknownModeIsNotIdentified(t *testing.T) {
	h := newIdentityHarness(t, fixedModes{"odd": {Mode: "something"}}, fixedPseudonymKeys{}, "odd")
	if err := h.fanout.Send(context.Background(), fourSources()); err == nil {
		t.Fatal("an unknown mode sent")
	}
	if n := h.receivers["odd"].Requests(); n != 0 {
		t.Fatalf("made %d requests", n)
	}
}

func TestUserOfPrincipal(t *testing.T) {
	for _, tc := range []struct {
		ref  string
		id   objectids.UserID
		user bool
	}{
		{"user:00000000-0000-0000-0000-000000000042", objectids.UserIDFromTestNumber(42), true},
		{"00000000-0000-0000-0000-000000000042", objectids.UserIDFromTestNumber(42), true},
		{"42", objectids.UserID{}, false},
		{"user:42", objectids.UserID{}, false},
		{"user:00000000-0000-0000-0000-000000000000", objectids.UserID{}, false},
		{"0", objectids.UserID{}, false},
		{"-5", objectids.UserID{}, false},
		{"user:+5", objectids.UserID{}, false},
		{"user:", objectids.UserID{}, false},
		{"", objectids.UserID{}, false},
		{"agent:binding-77", objectids.UserID{}, false},
		{"broker:elitea-main", objectids.UserID{}, false},
		{"system:permission_trimming", objectids.UserID{}, false},
		{"user:12a", objectids.UserID{}, false},
		{"99999999999999999999", objectids.UserID{}, false},
	} {
		id, ok := UserOfPrincipal(tc.ref)
		if id != tc.id || ok != tc.user {
			t.Errorf("UserOfPrincipal(%q) = %s, %v; want %s, %v", tc.ref, id, ok, tc.id, tc.user)
		}
	}
}

// An excerpt is free text that can name people: a pseudonymous sink gets
// none, with the label that says why, and keeps the reference; an
// identified sink gets it; the caller's batch is not changed.
func TestPseudonymousSinkGetsNoExcerpt(t *testing.T) {
	const text = "Hi, this is Maria Lopez about my order"
	modes := fixedModes{"pseudo": {Mode: IdentityPseudonymous}, "named": {Mode: IdentityIdentified}}
	h := newIdentityHarness(t, modes, fixedPseudonymKeys{"pseudo": sinkKey("ka", "a")}, "pseudo", "named")
	events := fourSources()
	sig := *events[3].Signal
	sig.Evidence = &SignalEvidence{Digest: plantedEvidence, Ref: "token", Excerpt: text}
	events[3].Signal = &sig
	if err := h.fanout.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	got, raw := receivedEvents(t, h.receivers["pseudo"])
	if bytes.Contains(raw, []byte("Maria")) {
		t.Fatalf("the pseudonymous sink received the excerpt: %s", raw)
	}
	s := got[events[3].EventID]
	if dig(s, "signal", "evidence", "ref") != "token" {
		t.Fatal("the pseudonymous sink lost the reference")
	}
	labels, _ := dig(s, "signal", "labels").([]any)
	if !slices.Contains(labels, any(securitysignal.LabelContentUnavailable+securitysignal.ContentUnavailablePseudonymous)) {
		t.Fatalf("labels %v", labels)
	}
	named, _ := receivedEvents(t, h.receivers["named"])
	if dig(named[events[3].EventID], "signal", "evidence", "excerpt") != text {
		t.Fatal("the identified sink lost the excerpt")
	}
	if events[3].Signal.Evidence.Excerpt != text || slices.Contains(events[3].Signal.Labels, securitysignal.LabelContentUnavailable+securitysignal.ContentUnavailablePseudonymous) {
		t.Fatal("pseudonymizing changed the caller's batch")
	}
}
