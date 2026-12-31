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

// A read in flight holds no lock and is not cancelled by the scrape that
// started it: a second scrape with a context that ends gives up on its own,
// the first scrape's cancellation does not fail the read, and a third scrape
// after the read gets its answer.
func TestSlowReadDoesNotBlockOrBindScrapes(t *testing.T) {
	m := NewMetrics(&countingDB{})
	release := make(chan struct{})
	started := make(chan struct{})
	var sawCancelled bool
	var calls int
	m.load = func(ctx context.Context) (map[string]float64, error) {
		calls++
		close(started)
		<-release
		sawCancelled = ctx.Err() != nil
		return map[string]float64{Capabilities[0]: 7, Capabilities[1]: 0}, nil
	}
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	first := make(chan string, 1)
	go func() {
		var out bytes.Buffer
		_ = m.WriteTextContext(firstCtx, &out)
		first <- out.String()
	}()
	<-started
	cancelFirst()

	waiting, cancelWaiting := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelWaiting()
	var out bytes.Buffer
	if err := m.WriteTextContext(waiting, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "{capability=") {
		t.Fatalf("a scrape that gave up wrote a sample:\n%s", out.String())
	}
	close(release)
	if body := <-first; !strings.Contains(body, `capability="agent.execute.application.v1"} 7`) {
		t.Fatalf("the read the first scraper started was cut by its cancellation:\n%s", body)
	}
	if sawCancelled || calls != 1 {
		t.Fatalf("read context cancelled=%v, reads=%d", sawCancelled, calls)
	}
	if body := scrape(t, m); !strings.Contains(body, "} 7") {
		t.Fatalf("the fresh read was not reused:\n%s", body)
	}
}
