package dbtest

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testPreparer(t *testing.T) (*preparer, *pgxpool.Pool) {
	t.Helper()
	server := ServerURL()
	if server == "" {
		t.Skipf("set %s to run the PostgreSQL tests", ServerURLEnv)
	}
	observer, err := pgxpool.New(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	p, err := newPreparer(server)
	if err != nil {
		t.Fatal(err)
	}
	return p, observer
}

// Every take gives another database, and after close the server has none of
// them: not the taken ones, and not the ones that were made and never taken.
func TestPreparerGivesPrivateCopiesAndLeavesNone(t *testing.T) {
	p, observer := testPreparer(t)
	ctx, cancel := context.WithTimeout(t.Context(), convertedBuildDeadline)
	defer cancel()

	before := databaseSequence.Load()
	seen := map[string]bool{}
	for range 2*readyCopies + 1 {
		name, err := p.take(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if seen[name] {
			t.Fatalf("%s was given to two tests", name)
		}
		seen[name] = true
		exists, err := databaseExists(ctx, observer, name)
		if err != nil || !exists {
			t.Fatalf("%s exists = %v, %v", name, exists, err)
		}
	}
	for name := range seen {
		p.drop(name)
	}
	if err := p.close(); err != nil {
		t.Fatal(err)
	}
	if made := databaseSequence.Load() - before; made <= int64(len(seen)) {
		t.Fatalf("%d copies for %d tests: no copy was made ahead", made, len(seen))
	}
	// The names of this process end in the sequence number, and no other test
	// of this package runs at the same time.
	prefix, _, _ := strings.Cut(newDatabaseName()[len("elitea_it_"):], "_")
	var left int
	if err := observer.QueryRow(ctx,
		"SELECT count(*) FROM pg_catalog.pg_database WHERE starts_with(datname, $1)",
		"elitea_it_"+prefix+"_").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d databases are left on the server", left)
	}
}

// One test takes its own copy and nothing is made ahead.
func TestPreparerMakesNoCopyAheadForOneTest(t *testing.T) {
	p, _ := testPreparer(t)
	before := databaseSequence.Load()
	name, err := p.take(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.drop(name)
	if err := p.close(); err != nil {
		t.Fatal(err)
	}
	if made := databaseSequence.Load() - before; made != 1 {
		t.Fatalf("%d copies for one test", made)
	}
}

// A drop that fails in the background is not lost: close returns it, and Run
// then fails the package.
func TestPreparerReportsAFailedDrop(t *testing.T) {
	p, _ := testPreparer(t)
	missing := newDatabaseName()
	p.drop(missing)
	err := p.close()
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("close = %v, want the failed drop of %s", err, missing)
	}
}
