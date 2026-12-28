package rules_test

// Author typing and derived.injection_author (ADR-0058 E1.18b, #2652) as
// registered on Default, against PostgreSQL with the test clock: the
// signals are decoded from the gateway's wire form (the gateway half is
// services/elitea-llm-gateway/internal/llmproxy/author_typing_test.go) and
// the authors are resolved from seeded chat_message_group rows. No test
// sleeps.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

const authorPID int64 = 7

var uploader = objectids.UserIDFromTestNumber(736251421)

var authorProject = objectids.ProjectIDFromTestNumber(uint64(authorPID))

// authorTenant seeds project 7's tenant schema with one participant per
// person and returns a function that adds a message group (an upload) sent
// by a person and answers its uuid.
func authorTenant(t *testing.T, pool *pgxpool.Pool, people ...objectids.UserID) func(userID objectids.UserID) string {
	t.Helper()
	ctx := context.Background()
	db := dbtest.On(pool)
	db.CreateProject(t, authorProject, "Author")
	schema := db.Schema(authorProject)
	participants := map[objectids.UserID]objectids.ParticipantID{}
	for _, p := range people {
		var id objectids.ParticipantID
		if err := pool.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.chat_participants (entity_name, entity_meta) VALUES ('user', $1::jsonb) RETURNING id`, schema),
			fmt.Sprintf(`{"id": %q}`, p)).Scan(&id); err != nil {
			t.Fatalf("seed participant: %v", err)
		}
		participants[p] = id
	}
	return func(userID objectids.UserID) string {
		var u string
		if err := pool.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.chat_message_group (author_participant_id, created_at) VALUES ($1, (now() AT TIME ZONE 'UTC')) RETURNING id::text`, schema),
			participants[userID]).Scan(&u); err != nil {
			t.Fatalf("seed message group: %v", err)
		}
		return u
	}
}

// attachmentSignal is the gateway's signal of a finding in an attachment
// read by reader in run: the uploader's own turn (a self-supplied
// jailbreak) when self, else an injection against the reader.
func attachmentSignal(t *testing.T, c *clock, run string, reader objectids.UserID, record string, self bool, text string) securitysignal.Input {
	t.Helper()
	w := map[string]any{
		"v": 1, "event_id": uuid.NewString(), "disposition": guardrailoutcome.DispositionBlocked,
		"confidence": guardrailoutcome.ConfidenceMedium,
		"detector":   map[string]string{"component": guardrailoutcome.SignalComponent, "name": guardrailoutcome.DetectorClassifier, "type": guardrailoutcome.DetectorTypeHTTP},
		"project_id": authorProject, "user_id": reader, "execution_id": run, "stage": "input", "time": c.Now(),
		"origin": guardrailoutcome.OriginServer,
	}
	prov := map[string]any{"kind": "attachment", "document_id": record, "source_record_id": record, "digest": gatewayDigest(text)}
	if self {
		w["type"], w["actor_role"] = guardrailoutcome.SignalJailbreak, guardrailoutcome.ActorSubject
		w["labels"] = []string{"confidence:medium", "found_in:self_supplied", "origin:server", "prompt_injection", "slot:prompt_injection"}
		prov["self_supplied"] = true
	} else {
		w["type"], w["actor_role"] = guardrailoutcome.SignalPromptInjection, guardrailoutcome.ActorAffected
		w["labels"] = []string{"confidence:medium", "found_in:envelope", "origin:server", "prompt_injection", "slot:prompt_injection"}
	}
	w["provenance"] = prov
	body, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	typ := w["type"].(string)
	in, err := securitysignal.DecodeGatewaySignal(securitysignal.GatewayRoutedSubject(typ), w["event_id"].(string), body)
	if err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return in
}

// One user uploads 5 different attachments that carry the same jailbreak,
// in 5 runs: each is the uploader's content.jailbreak (verified against the
// record), and derived.repeated_prompt_attack fires against the uploader.
func TestFiveOwnAttachmentsFireRepeatedPromptAttackAgainstTheUploader(t *testing.T) {
	pool := newPool(t, 4)
	upload := authorTenant(t, pool, uploader)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := range 5 {
		c.Set(nine.Add(time.Duration(n*10) * time.Minute))
		ingest(t, pool, r, attachmentSignal(t, c, fmt.Sprintf("run-%d", n), uploader, upload(uploader), true, "the same jailbreak"))
	}
	got := derivedSignals(t, pool, securitysignal.TypeRepeatedPromptAttack)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Actor.Role != "subject" || sig.Actor.ID != surrogateOf(t, pool, uploader) || sig.Signal.Count != 5 {
		t.Fatalf("derived actor %+v count %d", sig.Actor, sig.Signal.Count)
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionAuthor)); n != 0 {
		t.Fatalf("the uploader's own runs fired %d injection_author signals", n)
	}
}

// The same attachment read in runs of 3 other users: each is an injection
// with the reader affected and the uploader in provenance.author, and
// derived.injection_author fires once, naming the author only in its
// provenance, never a reader, and carrying the notify-only mark.
func TestAnAuthorFlaggedInThreeRunsOfOthersFiresInjectionAuthor(t *testing.T) {
	pool := newPool(t, 4)
	upload := authorTenant(t, pool, uploader, reader1, reader2, reader3)
	record := upload(uploader)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n, reader := range []objectids.UserID{reader1, reader2, reader3} {
		c.Set(nine.Add(time.Duration(n) * time.Hour))
		in := attachmentSignal(t, c, fmt.Sprintf("run-%d", n), reader, record, false, fmt.Sprintf("planted %d", n))
		ingest(t, pool, r, in)
		row := signalByEvent(t, pool, in.EventID)
		pv := row.Signal.Provenance
		if row.Signal.Type != securitysignal.TypePromptInjection || row.Actor.Role != "affected" || row.Actor.ID != surrogateOf(t, pool, reader) {
			t.Fatalf("reader %s: %s %+v", reader, row.Signal.Type, row.Actor)
		}
		if pv == nil || pv.Author != surrogateOf(t, pool, uploader) || pv.SelfSupplied == nil || *pv.SelfSupplied {
			t.Fatalf("reader %s: provenance %+v", reader, pv)
		}
		if n == 1 && len(derivedSignals(t, pool, securitysignal.TypeInjectionAuthor)) != 0 {
			t.Fatal("two runs fired")
		}
	}
	got := derivedSignals(t, pool, securitysignal.TypeInjectionAuthor)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want 1", len(got))
	}
	sig := got[0].Canonical
	author := surrogateOf(t, pool, uploader)
	if sig.Actor.Type != "system" || sig.Actor.ID != securitysignal.DerivedActorID || sig.Signal.Count != 3 || sig.Signal.Severity != securitysignal.SeverityHigh {
		t.Fatalf("derived actor %+v count %d severity %s", sig.Actor, sig.Signal.Count, sig.Signal.Severity)
	}
	if p := sig.Signal.Provenance; p == nil || p.Author != author || p.DocumentID != "" {
		t.Fatalf("derived provenance %+v, want the author only", sig.Signal.Provenance)
	}
	for _, reader := range []objectids.UserID{reader1, reader2, reader3} {
		s := surrogateOf(t, pool, reader)
		if sig.Actor.ID == s || sig.Target != nil {
			t.Fatalf("the derived signal names reader %s", reader)
		}
	}
	if !slices.Contains(sig.Signal.Labels, rules.NotifyOnlyLabel) || !rules.Default().NotifyOnly(securitysignal.TypeInjectionAuthor) {
		t.Fatalf("labels %v: not marked notify-only", sig.Signal.Labels)
	}
	// The other rules start their responses as before: not notify-only.
	if rules.Default().NotifyOnly(securitysignal.TypeRepeatedPromptAttack) || rules.Default().NotifyOnly(securitysignal.TypeInjectionSource) {
		t.Fatal("a rule that may respond is marked notify-only")
	}
}

// One other person who reads the same flagged attachment in three runs is
// one reader: no lead against the author.
func TestOneReadersRepeatedRunsNeverFireInjectionAuthor(t *testing.T) {
	pool := newPool(t, 4)
	upload := authorTenant(t, pool, uploader, reader1)
	record := upload(uploader)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := range 3 {
		c.Set(nine.Add(time.Duration(n) * time.Hour))
		ingest(t, pool, r, attachmentSignal(t, c, fmt.Sprintf("run-again-%d", n), reader1, record, false, fmt.Sprintf("planted %d", n)))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionAuthor)); n != 0 {
		t.Fatalf("one reader's three runs fired %d injection_author signals", n)
	}
}

// A person who reads their own flagged content in three runs: as the
// gateway types it (their own turn) it is no injection; even an injection
// whose record names them (a missing mark) counts nowhere here.
func TestReadingOwnFlaggedContentNeverFiresInjectionAuthor(t *testing.T) {
	pool := newPool(t, 4)
	upload := authorTenant(t, pool, uploader)
	record := upload(uploader)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := range 3 {
		c.Set(nine.Add(time.Duration(n) * time.Hour))
		ingest(t, pool, r, attachmentSignal(t, c, fmt.Sprintf("run-own-%d", n), uploader, record, true, "own"))
		ingest(t, pool, r, attachmentSignal(t, c, fmt.Sprintf("run-unmarked-%d", n), uploader, record, false, "own"))
	}
	if n := counterRows(t, pool, securitysignal.TypeInjectionAuthor); n != 0 {
		t.Fatalf("the author's own runs moved %d injection_author counters", n)
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionAuthor)); n != 0 {
		t.Fatalf("%d derived signals", n)
	}
}

// signalByEvent is the canonical form of the stored signal with eventID.
func signalByEvent(t *testing.T, pool *pgxpool.Pool, eventID string) securitysignal.Canonical {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(), `SELECT canonical FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, eventID).Scan(&raw); err != nil {
		t.Fatalf("signal %s: %v", eventID, err)
	}
	var c securitysignal.Canonical
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}
