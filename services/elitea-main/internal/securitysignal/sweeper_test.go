package securitysignal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A refusal other than a missing key counts toward MaxSummaryRejects; a
// missing key and a database failure never do.
func TestSweeperGivesUpOnlyOnRefusalsARetryDoesNotCure(t *testing.T) {
	s, err := NewSweeper(SweeperConfig{DB: nilDB{}, Ingester: NewIngester(IngesterConfig{})})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	keyMissing := reject(ReasonKeyMissing, ErrNoDigestKey)
	entry := reject("entry", ErrInvalidEntry)
	dbFailure := errors.New("connection reset")
	for range 2 * MaxSummaryRejects {
		s.backOff(objectids.V4FromTestNumber[objectids.ObjectID](1), now, givingUpRefusal(keyMissing))
		s.backOff(objectids.V4FromTestNumber[objectids.ObjectID](2), now, givingUpRefusal(dbFailure))
	}
	if s.givesUp(objectids.V4FromTestNumber[objectids.ObjectID](1)) || s.givesUp(objectids.V4FromTestNumber[objectids.ObjectID](2)) {
		t.Fatal("a missing key or a database failure gave a window up")
	}
	for n := 1; n < MaxSummaryRejects; n++ {
		if s.givesUp(objectids.V4FromTestNumber[objectids.ObjectID](3)) {
			t.Fatalf("gave up after %d refusals", n-1)
		}
		s.backOff(objectids.V4FromTestNumber[objectids.ObjectID](3), now, givingUpRefusal(entry))
	}
	if !s.givesUp(objectids.V4FromTestNumber[objectids.ObjectID](3)) {
		t.Fatalf("not given up after %d refusals", MaxSummaryRejects-1)
	}
	// The backoff doubles from the interval and stops at MaxSweepBackoff.
	if f := s.failures[objectids.V4FromTestNumber[objectids.ObjectID](2)]; !f.next.Equal(now.Add(MaxSweepBackoff)) {
		t.Fatalf("backoff after %d failures: %v", f.attempts, f.next.Sub(now))
	}
	s.backOff(objectids.V4FromTestNumber[objectids.ObjectID](4), now, false)
	if f := s.failures[objectids.V4FromTestNumber[objectids.ObjectID](4)]; !f.next.Equal(now.Add(DefaultSweepInterval)) {
		t.Fatalf("first backoff %v, want the interval", f.next.Sub(now))
	}
	s.backOff(objectids.V4FromTestNumber[objectids.ObjectID](4), now, false)
	if f := s.failures[objectids.V4FromTestNumber[objectids.ObjectID](4)]; !f.next.Equal(now.Add(2 * DefaultSweepInterval)) {
		t.Fatalf("second backoff %v, want twice the interval", f.next.Sub(now))
	}
}

// nilDB is a SweeperDB the unit tests never call.
type nilDB struct{ SweeperDB }

// execOnlyDB answers Exec (the empty-window close) and records it; any
// other call panics through the nil embedded interface.
type execOnlyDB struct {
	SweeperDB
	execs int
}

func (d *execOnlyDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	d.execs++
	return pgconn.CommandTag{}, nil
}

// With the store switch off the sweeper closes empty windows only: it lists
// no window to summarise (no Query), so no window with repeats is closed
// without its summary.
func TestSweeperLeavesWindowsOpenWhileTheStoreIsOff(t *testing.T) {
	db := &execOnlyDB{}
	s, err := NewSweeper(SweeperConfig{DB: db, Ingester: NewIngester(IngesterConfig{StoreDisabled: true})})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Sweep(context.Background())
	if err != nil || res.Summarized != 0 || res.ClosedNoSummary != 0 || db.execs != 1 {
		t.Fatalf("sweep with the store off: %+v, %v, %d execs", res, err, db.execs)
	}
}
