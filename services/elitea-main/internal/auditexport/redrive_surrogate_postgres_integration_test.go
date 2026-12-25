package auditexport

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// A re-drive to a pseudonymous sink names a person by the same pseudonym as
// the first send: the surrogates the identity transform keys are never in
// the stored envelope, so the re-drive finds them again from the user id.
// A person erased since then is "unknown", and no mapping row is made.
func TestARedriveKeepsThePseudonymOfTheSignalActorAndTheAcknowledger(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	var userID = objectids.UserIDFromTestNumber(41)
	var surrogate string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		surrogate, err = securitysignal.SurrogateFor(ctx, tx, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id := userID.String()

	// The identified forms decision 7 stores: the user id, no surrogate.
	signal := Event{Schema: SchemaVersion, EventID: uuid.NewString(), Time: time.Now().UTC().Format(time.RFC3339Nano),
		Source: SourceSecuritySignal, EventType: "security_signal", Action: "access.cross_tenant", Outcome: OutcomeFailure,
		Actor: Actor{Type: "user", ID: id, Role: "subject"}}
	link := chainLink{id: 1, stream: StreamSecuritySignals, partition: "3", sinceEpoch: 7, breakAt: 4, ackEpoch: 7, ackAt: 9,
		surrogate: surrogate, reason: "r", keyID: "k", signature: make([]byte, 64), createdAt: time.Now()}.event(id)
	gone := signal
	gone.EventID = uuid.NewString()
	gone.Actor.ID = "9999" // no mapping row: never seen, or erased

	var letters []redriveLetter
	for i, e := range []Event{signal, link, gone} {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeDeadLetter("ref", raw)
		if err != nil {
			t.Fatal(err)
		}
		letters = append(letters, redriveLetter{id: int64(i + 1), event: decoded})
	}
	if err := restoreSurrogates(ctx, pool, letters); err != nil {
		t.Fatal(err)
	}

	p := pseudonymizer{key: sinkKey("k", "s")[0]}
	want := p.person(surrogate)
	if got := p.event(letters[0].event).Actor.ID; got != want {
		t.Fatalf("the re-driven signal actor is %q, want the person's pseudonym %q", got, want)
	}
	if got := p.event(letters[1].event).Details.(ChainLinkDetails).AcknowledgedBy; got != want {
		t.Fatalf("the re-driven acknowledger is %q, want the person's pseudonym %q", got, want)
	}
	if got := p.event(letters[2].event).Actor.ID; got != unknownID {
		t.Fatalf("a person with no mapping is %q, want %q", got, unknownID)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_subjects WHERE user_id = '00000000-0000-0000-0000-000000009999'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the re-drive made %d mapping rows for a person with none (%v)", rows, err)
	}
}
