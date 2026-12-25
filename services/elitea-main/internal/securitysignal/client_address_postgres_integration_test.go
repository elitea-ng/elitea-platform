package securitysignal

// The clear client address (owner decision of 2026-12-04, ADR-0058 decision
// 7) against a real PostgreSQL: ingest keeps it in the side column for every
// access.* signal, with or without a person, and for no other type; erasure
// of a person (Delete) nulls it on that person's rows only, and the chain
// still verifies. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func clientKeyOf(t *testing.T, pool *pgxpool.Pool, eventID string) *string {
	t.Helper()
	var key *string
	if err := pool.QueryRow(context.Background(),
		`SELECT client_key FROM elitea_runtime.security_signals WHERE event_id = $1::text::uuid`, eventID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return key
}

func addressedInput(signalType string, userID objectids.UserID, clientKey string) Input {
	in := validInput()
	in.Type, in.ClientKey, in.ProjectID = signalType, clientKey, objectids.ProjectIDFromTestNumber(uint64(0))
	in.Actor = InputActor{Type: "user", UserID: userID, Role: "subject"}
	in.Disposition = DispositionRejected
	return in
}

func TestTheClearClientKeyIsKeptForAccessSignalsOnly(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()

	person := addressedInput(TypeAuthzDenied, objectids.UserIDFromTestNumber(3101), "203.0.113.7")
	ingestOne(t, pool, ing, person)
	if key := clientKeyOf(t, pool, person.EventID); key == nil || *key != "203.0.113.7" {
		t.Fatalf("an access.* signal with a person kept %v, want the clear key", key)
	}
	ipv6 := addressedInput(TypeEscalationRefused, objectids.UserIDFromTestNumber(3101), "2001:db8:1:2::/64")
	ipv6.AttributeValue = "role_permission_not_held"
	ingestOne(t, pool, ing, ipv6)
	if key := clientKeyOf(t, pool, ipv6.EventID); key == nil || *key != "2001:db8:1:2::/64" {
		t.Fatalf("an IPv6 /64 key: %v", key)
	}

	other := validInput()
	other.ClientKey = "203.0.113.8"
	row, _ := ingestOne(t, pool, ing, other)
	if key := clientKeyOf(t, pool, other.EventID); key != nil {
		t.Fatalf("a %s signal kept the clear key %q", other.Type, *key)
	}
	// The chained digest is kept for every type.
	if c := canonicalOf(t, row); c.ClientKeyDigest == "" {
		t.Fatal("the keyed digest of the client key is missing")
	}
}

func TestErasureNullsThePersonsClientKeysOnly(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	ctx := context.Background()

	erased := addressedInput(TypeAuthzDenied, objectids.UserIDFromTestNumber(3201), "198.51.100.1")
	erasedRow, _ := ingestOne(t, pool, ing, erased)
	erasedAgain := addressedInput(TypeEscalationRefused, objectids.UserIDFromTestNumber(3201), "198.51.100.1")
	erasedAgain.AttributeValue = "role_self_escalation"
	ingestOne(t, pool, ing, erasedAgain)
	kept := addressedInput(TypeAuthzDenied, objectids.UserIDFromTestNumber(3202), "198.51.100.2")
	ingestOne(t, pool, ing, kept)
	anonymous := addressedInput(TypeAuthzDenied, objectids.UserID{}, "198.51.100.3")
	anonymous.Actor = InputActor{Type: "unknown", Role: "subject"}
	ingestOne(t, pool, ing, anonymous)

	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Delete(ctx, tx, objectids.UserIDFromTestNumber(3201)) }); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	for _, id := range []string{erased.EventID, erasedAgain.EventID} {
		if key := clientKeyOf(t, pool, id); key != nil {
			t.Fatalf("row %s of the erased person still holds a client key", id)
		}
	}
	if key := clientKeyOf(t, pool, kept.EventID); key == nil || *key != "198.51.100.2" {
		t.Fatalf("another person's row lost its key: %v", key)
	}
	if key := clientKeyOf(t, pool, anonymous.EventID); key == nil || *key != "198.51.100.3" {
		t.Fatalf("a row with no person lost its key: %v", key)
	}
	if report := verifyEpoch(t, pool, erasedRow.Partition, erasedRow.Epoch); report.Break != nil || report.Checked < 4 {
		t.Fatalf("the chain does not verify after erasure: %+v %v", report, report.Break)
	}
}
