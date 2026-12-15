package auditexport

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A pass that skipped a busy sink goes first; giving the turn up, or the
// turn lapsing, lets the others try again.
func TestSinkTurnsGoToTheOldestClaimUntilGivenUp(t *testing.T) {
	var db *pgxpool.Pool
	key := turnKey(db, "turns")
	t.Cleanup(func() { takeTurn(key, "a"); takeTurn(key, "b") })
	now := time.Now()
	claimTurn(key, "a", now)
	if mayTry(key, "b", now) {
		t.Fatal("a pass without a claim tried before the older claim")
	}
	if !mayTry(key, "a", now) {
		t.Fatal("the oldest claim may not try")
	}
	claimTurn(key, "b", now.Add(time.Millisecond))
	if mayTry(key, "b", now) || !mayTry(key, "a", now) {
		t.Fatal("the newer claim went before the older")
	}
	releaseTurn(db, "turns", "a")
	if !mayTry(key, "b", now) {
		t.Fatal("a given-up turn still held the others back")
	}
	claimTurn(key, "a", now)
	if !mayTry(key, "b", now.Add(sinkTurnTTL+time.Second)) {
		t.Fatal("a turn nobody came back for did not lapse")
	}
}

// A DB that is not a pointer keys the turns by the sink alone, and never
// panics as a map key.
func TestSinkTurnKeyOfAValueDB(t *testing.T) {
	type wrapped struct {
		DB
		tags []string
	}
	if key := turnKey(wrapped{tags: []string{"x"}}, "s"); key.db != 0 || key.sink != "s" {
		t.Fatalf("key = %+v", key)
	}
}
