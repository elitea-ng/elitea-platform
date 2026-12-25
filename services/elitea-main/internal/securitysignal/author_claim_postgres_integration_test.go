package securitysignal

// The author claim check at ingest (ADR-0058 E1.18b, issue #2652;
// author_claim.go) against PostgreSQL: signals decoded from the gateway's
// wire form, authors resolved from seeded tenant records.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// groupUUIDOf is the uuid of a seeded message group.
func groupUUIDOf(t *testing.T, pool *pgxpool.Pool, projectID, groupID int64) string {
	t.Helper()
	schema := dbtest.On(pool).Schema(testProjectOf(projectID))
	var u string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT uuid::text FROM %s.chat_message_group WHERE id = $1`, schema), groupID).Scan(&u); err != nil {
		t.Fatalf("group uuid: %v", err)
	}
	return u
}

// groupOfAttachment is the message group an attachment item hangs on.
func groupOfAttachment(t *testing.T, pool *pgxpool.Pool, projectID, attachmentID int64) int64 {
	t.Helper()
	schema := dbtest.On(pool).Schema(testProjectOf(projectID))
	var id int64
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT message_group_id FROM %s.chat_message_items WHERE id = $1`, schema), attachmentID).Scan(&id); err != nil {
		t.Fatalf("attachment group: %v", err)
	}
	return id
}

// claimWire is a gateway prompt-attack signal of user, as the gateway
// publishes it: a self-supplied jailbreak when claim, else an injection
// with the reader affected.
func claimWire(t *testing.T, user objectids.UserID, record string, claim bool) Input {
	t.Helper()
	w := map[string]any{
		"v": 1, "event_id": uuid.NewString(), "disposition": "blocked", "confidence": "medium",
		"detector":   map[string]string{"component": guardrailoutcome.SignalComponent, "name": guardrailoutcome.DetectorClassifier, "type": "http"},
		"project_id": "00000000-0000-0000-0000-000000000007", "user_id": user, "execution_id": "run-" + uuid.NewString(), "stage": "input",
		"time": time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), "origin": "server",
	}
	prov := map[string]any{"kind": "attachment", "source_record_id": record, "document_id": record}
	if claim {
		w["type"], w["actor_role"] = guardrailoutcome.SignalJailbreak, "subject"
		w["labels"] = []string{"confidence:medium", "found_in:self_supplied", "origin:server", "prompt_injection"}
		prov["self_supplied"] = true
	} else {
		w["type"], w["actor_role"] = guardrailoutcome.SignalPromptInjection, "affected"
		w["labels"] = []string{"confidence:medium", "found_in:envelope", "origin:server", "prompt_injection"}
	}
	w["provenance"] = prov
	body, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	in, err := DecodeGatewaySignal(GatewayRoutedSubject(w["type"].(string)), w["event_id"].(string), body)
	if err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return in
}

// skillClaimWire is claimWire for an untrusted skill version: the record
// is the decimal skill_version id in the run's project, where the snapshot
// was read (project_skills.go).
func skillClaimWire(t *testing.T, user objectids.UserID, record string) Input {
	t.Helper()
	w := map[string]any{
		"v": 1, "event_id": uuid.NewString(), "disposition": "blocked", "confidence": "medium",
		"detector":   map[string]string{"component": guardrailoutcome.SignalComponent, "name": guardrailoutcome.DetectorClassifier, "type": "http"},
		"project_id": "00000000-0000-0000-0000-000000000007", "user_id": user, "execution_id": "run-" + uuid.NewString(), "stage": "input",
		"time": time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), "origin": "server",
		"type": guardrailoutcome.SignalJailbreak, "actor_role": "subject",
		"labels":     []string{"confidence:medium", "found_in:self_supplied", "origin:server", "prompt_injection"},
		"provenance": map[string]any{"kind": "skill", "source_record_id": record, "document_id": record, "self_supplied": true},
	}
	body, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	in, err := DecodeGatewaySignal(GatewayRoutedSubject(guardrailoutcome.SignalJailbreak), w["event_id"].(string), body)
	if err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return in
}

// A skill version is verified in the run's project, where the forked
// skill's base version lives: its author's claim is kept, another reader's
// is refused as not_author.
func TestASkillClaimIsVerifiedInTheRunsProject(t *testing.T) {
	pool := newLedgerPool(t, 4)
	records := seedAuthorRecords(t, pool, 7)
	ing := newTestIngester()
	version := records.skillVersion
	row, _ := ingestOne(t, pool, ing, skillClaimWire(t, authorUploaderUserID, version))
	if c := canonicalOf(t, row); c.Signal.Type != TypeJailbreak || c.Actor.Role != "subject" {
		t.Fatalf("the skill's author: %s %+v", c.Signal.Type, c.Actor)
	}
	row, _ = ingestOne(t, pool, ing, skillClaimWire(t, authorActorUserID, version))
	if c := canonicalOf(t, row); c.Signal.Type != TypePromptInjection || c.Actor.Role != "affected" || c.Signal.Provenance.Author != "" {
		t.Fatalf("another reader: %s %+v %+v", c.Signal.Type, c.Actor, c.Signal.Provenance)
	}
	if got := claimCounts(t, ing); got[`reason="not_author"`] != 1 || got[`reason="unverifiable"`] != 0 {
		t.Fatalf("counter %v", got)
	}
}

func claimCounts(t *testing.T, ing *Ingester) map[string]float64 {
	t.Helper()
	return scrapeSeries(t, writeText(t, ing.Metrics()))[MetricAuthorClaimRefused]
}

// A claim that the record verifies keeps the jailbreak, names the person as
// subject and as the author, self_supplied, and counts nothing.
func TestAVerifiedAuthorClaimIsTheAuthorsJailbreak(t *testing.T) {
	pool := newLedgerPool(t, 4)
	records := seedAuthorRecords(t, pool, 7)
	own := groupUUIDOf(t, pool, 7, groupOfAttachment(t, pool, 7, records.ownAttachment))
	ing := newTestIngester()
	row, _ := ingestOne(t, pool, ing, claimWire(t, authorActorUserID, own, true))
	c := canonicalOf(t, row)
	pv := c.Signal.Provenance
	if c.Signal.Type != TypeJailbreak || c.Actor.Role != "subject" || c.Actor.ID != surrogateOf(t, pool, authorActorUserID) {
		t.Fatalf("signal %s actor %+v", c.Signal.Type, c.Actor)
	}
	if pv == nil || pv.Author != c.Actor.ID || pv.SelfSupplied == nil || !*pv.SelfSupplied {
		t.Fatalf("provenance %+v", pv)
	}
	if !slices.Contains(c.Signal.Labels, "found_in:self_supplied") {
		t.Fatalf("labels %v", c.Signal.Labels)
	}
	for reason, n := range claimCounts(t, ing) {
		if n != 0 {
			t.Fatalf("counter %s = %v", reason, n)
		}
	}
}

// A worker that sets author_is_actor on a part Main did not mark: another
// person's attachment, a record that does not exist, a kind with no author
// record. Each is refused: stored as an injection with the reader
// affected, the claim and the record removed, so the signal names nobody
// (not the reader as actor, not the other person as author), and counted.
func TestAForgedAuthorClaimIsRefusedAndNamesNobody(t *testing.T) {
	pool := newLedgerPool(t, 4)
	records := seedAuthorRecords(t, pool, 7)
	other := groupUUIDOf(t, pool, 7, groupOfAttachment(t, pool, 7, records.otherAttachment))
	agent := groupUUIDOf(t, pool, 7, records.agentMessage)
	ing := newTestIngester()
	cases := []struct {
		name, record, reason string
	}{
		{"another person's attachment", other, AuthorClaimNotAuthor},
		{"a record that does not exist", uuid.NewString(), AuthorClaimUnverifiable},
		{"a message an agent sent", agent, AuthorClaimUnverifiable},
		{"another person's attachment by its old decimal id", strconv.FormatInt(records.otherAttachment, 10), AuthorClaimNotAuthor},
	}
	reader := surrogateOrIssue(t, pool, authorActorUserID)
	uploader := surrogateOrIssue(t, pool, authorUploaderUserID)
	for _, tc := range cases {
		row, _ := ingestOne(t, pool, ing, claimWire(t, authorActorUserID, tc.record, true))
		c := canonicalOf(t, row)
		if c.Signal.Type != TypePromptInjection || c.Actor.Role != "affected" {
			t.Fatalf("%s: type %s actor %+v", tc.name, c.Signal.Type, c.Actor)
		}
		pv := c.Signal.Provenance
		if pv == nil || pv.Author != "" || pv.SelfSupplied != nil {
			t.Fatalf("%s: provenance %+v", tc.name, pv)
		}
		if slices.Contains(c.Signal.Labels, "found_in:self_supplied") {
			t.Fatalf("%s: the claim label was kept: %v", tc.name, c.Signal.Labels)
		}
		raw := string(row.Canonical)
		if c.Target != nil && (c.Target.ID == reader || c.Target.ID == uploader) {
			t.Fatalf("%s: a person is the target: %s", tc.name, raw)
		}
		if pv.Author == uploader || c.Actor.Role == "subject" {
			t.Fatalf("%s: the refused claim names a person: %s", tc.name, raw)
		}
	}
	got := claimCounts(t, ing)
	if got[`reason="not_author"`] != 2 || got[`reason="unverifiable"`] != 2 || got[`reason="mark_missing"`] != 0 {
		t.Fatalf("counter %v", got)
	}
	// Refused claims moved no repeated_prompt_attack material: no
	// jailbreak was stored.
	if n := countSignals(t, pool, `signal_type = 'content.jailbreak'`); n != 0 {
		t.Fatalf("%d jailbreaks stored", n)
	}
}

// A reconciled verdict row keeps no record, so its claim is unverifiable:
// an injection with no author, counted.
func TestAReconciledSelfSuppliedVerdictIsUnverifiable(t *testing.T) {
	pool := newLedgerPool(t, 4)
	seedAuthorRecords(t, pool, 7)
	ing := newTestIngester()
	w, ok := verdictWire(reconcileRow{
		id: 1, at: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC), eventID: uuid.NewString(), projectID: objectids.ProjectIDFromTestNumber(uint64(7)), userID: authorActorUserID,
		executionID: "run-r", detectorType: "http", outcome: "blocked", stage: "input",
		labels: []string{"confidence:medium", "found_in:self_supplied", "origin:server", "prompt_injection", "slot:prompt_injection"},
	})
	if !ok || w.Type != TypeJailbreak {
		t.Fatalf("the shared table types the row %+v %v", w, ok)
	}
	in, err := inputFromWire(GatewayRoutedSubject(w.Type), w.EventID, w)
	if err != nil {
		t.Fatal(err)
	}
	if !in.authorClaim {
		t.Fatal("the reconciled row is not a claim")
	}
	row, _ := ingestOne(t, pool, ing, in)
	c := canonicalOf(t, row)
	if c.Signal.Type != TypePromptInjection || c.Actor.Role != "affected" || c.Signal.Provenance != nil {
		t.Fatalf("reconciled: %s %+v %+v", c.Signal.Type, c.Actor, c.Signal.Provenance)
	}
	if got := claimCounts(t, ing); got[`reason="unverifiable"`] != 1 {
		t.Fatalf("counter %v", got)
	}
}

// An injection whose record names the reader, on an envelope the worker
// did not mark: the type is kept (an omitted mark is not a claim) and the
// missing mark is counted. Another person's attachment is not counted.
func TestAMissingMarkIsCountedNotRetyped(t *testing.T) {
	pool := newLedgerPool(t, 4)
	records := seedAuthorRecords(t, pool, 7)
	own := groupUUIDOf(t, pool, 7, groupOfAttachment(t, pool, 7, records.ownAttachment))
	other := groupUUIDOf(t, pool, 7, groupOfAttachment(t, pool, 7, records.otherAttachment))
	ing := newTestIngester()
	row, _ := ingestOne(t, pool, ing, claimWire(t, authorActorUserID, own, false))
	if c := canonicalOf(t, row); c.Signal.Type != TypePromptInjection || c.Actor.Role != "affected" {
		t.Fatalf("own record without the mark: %s %+v", c.Signal.Type, c.Actor)
	}
	row, _ = ingestOne(t, pool, ing, claimWire(t, authorActorUserID, other, false))
	c := canonicalOf(t, row)
	if c.Signal.Provenance == nil || c.Signal.Provenance.Author != surrogateOf(t, pool, authorUploaderUserID) {
		t.Fatalf("another person's attachment names its uploader: %+v", c.Signal.Provenance)
	}
	if got := claimCounts(t, ing); got[`reason="mark_missing"`] != 1 || got[`reason="not_author"`] != 0 {
		t.Fatalf("counter %v", got)
	}
}

// A redelivered claim (a duplicate event id) is counted once.
func TestARedeliveredRefusalIsCountedOnce(t *testing.T) {
	pool := newLedgerPool(t, 4)
	seedAuthorRecords(t, pool, 7)
	ing := newTestIngester()
	in := claimWire(t, authorActorUserID, uuid.NewString(), true)
	ingestOne(t, pool, ing, in)
	if _, out := ingestOne(t, pool, ing, in); !out.Duplicate {
		t.Fatal("not a duplicate")
	}
	if got := claimCounts(t, ing); got[`reason="unverifiable"`] != 1 {
		t.Fatalf("counter %v", got)
	}
}

// surrogateOrIssue is the person's surrogate, issuing it when the test has
// not stored a signal of theirs yet.
func surrogateOrIssue(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) string {
	t.Helper()
	var s string
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		s, err = SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}
