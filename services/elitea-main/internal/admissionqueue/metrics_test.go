package admissionqueue

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type countingDB struct {
	calls int
	err   error
}

func (d *countingDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	d.calls++
	return nil, d.err
}

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	var out bytes.Buffer
	if err := m.WriteTextContext(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// Without a database the family is declared and has no sample, so the name is
// in the scrape's family list (the golden names file) and nothing is faked.
func TestNoDatabaseWritesTheHeaderOnly(t *testing.T) {
	body := scrape(t, NewMetrics(nil))
	if !strings.Contains(body, "# TYPE admission_queue_age_seconds gauge") || strings.Contains(body, "{capability=") {
		t.Fatalf("unexpected body:\n%s", body)
	}
}

// A failing read writes no sample, and a second scrape inside the cache window
// does not query again.
func TestAFailedReadWritesNoSampleAndIsCached(t *testing.T) {
	db := &countingDB{err: errors.New("down")}
	m := NewMetrics(db)
	now := time.Now()
	m.now = func() time.Time { return now }
	for range 3 {
		if body := scrape(t, m); strings.Contains(body, "{capability=") {
			t.Fatalf("a failed read wrote a sample:\n%s", body)
		}
	}
	if db.calls != 1 {
		t.Fatalf("%d queries inside the cache window, want 1", db.calls)
	}
	now = now.Add(CacheTTL + time.Second)
	scrape(t, m)
	if db.calls != 2 {
		t.Fatalf("%d queries after the cache expired, want 2", db.calls)
	}
}
