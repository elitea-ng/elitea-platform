package objectkeys

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type censusDB struct {
	exists bool
	err    error
	asked  int
}

type censusRow struct{ db *censusDB }

func (r censusRow) Scan(dest ...any) error {
	r.db.asked++
	if r.db.err != nil {
		return r.db.err
	}
	*(dest[0].(*bool)) = r.db.exists
	return nil
}

func (d *censusDB) QueryRow(context.Context, string, ...any) pgx.Row { return censusRow{d} }
func (d *censusDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("not used")
}

// No key: the answer is no and is asked again after the TTL, so a replica that is
// off notices the first key of another replica. A key: the answer stays yes.
func TestCensusAsksAgainOnlyWhileThereIsNoKey(t *testing.T) {
	db := &censusDB{}
	census := NewCensus(db, 20*time.Millisecond)
	ctx := context.Background()
	if census.KeysExist(ctx) || census.KeysExist(ctx) {
		t.Fatal("no key exists")
	}
	if db.asked != 1 {
		t.Fatalf("asked %d times inside the TTL, want 1", db.asked)
	}
	db.exists = true
	time.Sleep(40 * time.Millisecond)
	if !census.KeysExist(ctx) {
		t.Fatal("the first key was not noticed after the TTL")
	}
	db.exists = false
	asked := db.asked
	if !census.KeysExist(ctx) || db.asked != asked {
		t.Fatal("a yes must stay a yes without another question")
	}
}

func TestCensusSaysYesWhenItCannotTell(t *testing.T) {
	db := &censusDB{err: errors.New("the database is down")}
	if !NewCensus(db, time.Hour).KeysExist(context.Background()) {
		t.Fatal("an error must not switch the checks off")
	}
	db.err = &pgconn.PgError{Code: "42P01"}
	if NewCensus(db, time.Hour).KeysExist(context.Background()) {
		t.Fatal("a database without the table has no key")
	}
}
