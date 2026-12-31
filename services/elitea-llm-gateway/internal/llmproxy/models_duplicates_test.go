package llmproxy

// models_duplicates_test.go — two rows with one model name (issue #4851).
//
// The order never changed: the caller's own project before the public one, the
// older row first inside a scope. What was missing is a signal. A new working
// row hidden by an older row of the same name looked like "the new credential
// does not work".

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

func newLoggedResolver(db modelRowQuerier, buf *bytes.Buffer, public string) (*ModelResolver, *time.Time) {
	clock := time.Now()
	r := NewModelResolver(ModelResolverConfig{
		DB:              db,
		PublicProjectID: public,
		Logger:          slog.New(slog.NewTextHandler(buf, nil)),
		Now:             func() time.Time { return clock },
	})
	return r, &clock
}

// Two rows of one scope with one name: one warning that names the name and
// both rows, the counter moves by one, and the OLDER row still wins.
func TestTwoRowsOfOneNameWarnOnceAndTheFirstWins(t *testing.T) {
	db := &fakeModelDB{rows: []fakeModelRow{
		{title: "gpt-x", id: "row-old"},
		{title: "gpt-x", id: "row-new"},
		{title: "other", id: "row-other"},
	}}
	var buf bytes.Buffer
	r, _ := newLoggedResolver(db, &buf, "")
	before := metrics.ModelDuplicateNames.Value()

	got := modelIDs(r.List(context.Background(), modelCaller))
	if len(got) != 2 || got[0] != "gpt-x" || got[1] != "other" {
		t.Fatalf("ids = %v, want [gpt-x other]", got)
	}
	log := buf.String()
	if strings.Count(log, "carry the same model name") != 1 {
		t.Fatalf("want exactly one duplicate warning, log:\n%s", log)
	}
	for _, want := range []string{"gpt-x", "row-old", "row-new"} {
		if !strings.Contains(log, want) {
			t.Fatalf("the warning does not name %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "row-other") {
		t.Fatalf("the warning names a row that is no duplicate:\n%s", log)
	}
	if d := metrics.ModelDuplicateNames.Value() - before; d != 1 {
		t.Fatalf("duplicate counter moved by %d, want 1", d)
	}
}

// The caller's own row beats the public row of the same name, and that is by
// design: no warning, no count.
func TestOwnRowBeatsPublicRowWithoutAWarning(t *testing.T) {
	db := &fakeModelDB{bySchema: map[string][]fakeModelRow{
		modelCaller: {{title: "shared-name", id: "own-row"}},
		modelPublic: {{title: "shared-name", id: "public-row", shared: true}},
	}}
	var buf bytes.Buffer
	r, _ := newLoggedResolver(db, &buf, modelPublic)
	before := metrics.ModelDuplicateNames.Value()

	got := modelIDs(r.List(context.Background(), modelCaller))
	if len(got) != 1 || got[0] != "shared-name" {
		t.Fatalf("ids = %v, want one shared-name", got)
	}
	if buf.Len() != 0 && strings.Contains(buf.String(), "carry the same model name") {
		t.Fatalf("a public row hidden by an own row is no duplicate, log:\n%s", buf.String())
	}
	if d := metrics.ModelDuplicateNames.Value() - before; d != 0 {
		t.Fatalf("duplicate counter moved by %d, want 0", d)
	}
}

// A flush makes an edit visible at once; without it the cache holds for its
// TTL. Both halves, so a Flush that did nothing would fail the first.
func TestFlushShowsAnEditAtOnceAndTheTTLBoundsItOtherwise(t *testing.T) {
	db := &fakeModelDB{rows: []fakeModelRow{{title: "before", id: "r1"}}}
	var buf bytes.Buffer
	r, clock := newLoggedResolver(db, &buf, "")
	ctx := context.Background()

	if got := modelIDs(r.List(ctx, modelCaller)); len(got) != 1 || got[0] != "before" {
		t.Fatalf("first list = %v", got)
	}
	db.rows = []fakeModelRow{{title: "after", id: "r1"}}
	if got := modelIDs(r.List(ctx, modelCaller)); got[0] != "before" {
		t.Fatalf("list = %v: the cache must hold until it is flushed or expires", got)
	}
	if n := r.Flush(); n != 1 {
		t.Fatalf("Flush dropped %d lists, want 1", n)
	}
	if got := modelIDs(r.List(ctx, modelCaller)); got[0] != "after" {
		t.Fatalf("list after a flush = %v, want the edit", got)
	}

	// Without a flush the edit shows when the TTL has passed.
	db.rows = []fakeModelRow{{title: "later", id: "r1"}}
	*clock = clock.Add(DefaultModelsCacheTTL + time.Second)
	if got := modelIDs(r.List(ctx, modelCaller)); got[0] != "later" {
		t.Fatalf("list after the TTL = %v, want the edit", got)
	}
}

// gatedModelDB holds each query until release is closed, and counts them.
type gatedModelDB struct {
	inner   *fakeModelDB
	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	queries int
}

func (g *gatedModelDB) Query(ctx context.Context, sql string, args ...any) (modelRows, error) {
	g.mu.Lock()
	g.queries++
	first := g.queries == 1
	g.mu.Unlock()
	if first {
		close(g.started)
		<-g.release
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inner.Query(ctx, sql, args...)
}

// A refresh that began before a change event must not write the old list back
// with a fresh TTL: the next call reads the new rows (issue 4851).
func TestARefreshThatBeganBeforeAFlushDoesNotStoreItsResult(t *testing.T) {
	inner := &fakeModelDB{rows: []fakeModelRow{{title: "old", id: "r1"}}}
	gated := &gatedModelDB{inner: inner, started: make(chan struct{}), release: make(chan struct{})}
	var buf bytes.Buffer
	r, _ := newLoggedResolver(gated, &buf, "")

	done := make(chan []string)
	go func() { done <- modelIDs(r.List(context.Background(), modelCaller)) }()
	<-gated.started
	gated.mu.Lock()
	inner.rows = []fakeModelRow{{title: "new", id: "r1"}}
	gated.mu.Unlock()
	r.Flush() // the change event arrives while the refresh is reading
	close(gated.release)
	<-done

	if got := modelIDs(r.List(context.Background(), modelCaller)); len(got) != 1 || got[0] != "new" {
		t.Fatalf("list = %v: the refresh that began before the flush stored the old list", got)
	}
}

// All requests that miss at once make one query.
func TestRequestsThatMissTogetherMakeOneQuery(t *testing.T) {
	inner := &fakeModelDB{rows: []fakeModelRow{{title: "m", id: "r1"}}}
	gated := &gatedModelDB{inner: inner, started: make(chan struct{}), release: make(chan struct{})}
	var buf bytes.Buffer
	r, _ := newLoggedResolver(gated, &buf, "")

	const callers = 20
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := modelIDs(r.List(context.Background(), modelCaller)); len(got) != 1 {
				t.Errorf("list = %v", got)
			}
		}()
	}
	<-gated.started
	time.Sleep(50 * time.Millisecond) // let the others reach the wait
	close(gated.release)
	wg.Wait()
	// The model read and the credential read are two statements of one refresh.
	gated.mu.Lock()
	defer gated.mu.Unlock()
	if gated.queries > 2 {
		t.Fatalf("%d statements for %d callers, want the 2 of one refresh", gated.queries, callers)
	}
}

// A database error after a flush serves the stale list: the change event must
// not turn a blip into a refused inference.
func TestAFailedRefreshAfterAFlushServesTheStaleList(t *testing.T) {
	db := &fakeModelDB{rows: []fakeModelRow{{title: "kept", id: "r1"}}}
	var buf bytes.Buffer
	r, _ := newLoggedResolver(db, &buf, "")
	ctx := context.Background()
	if got := modelIDs(r.List(ctx, modelCaller)); len(got) != 1 {
		t.Fatalf("first list = %v", got)
	}
	r.Flush()
	db.err = errors.New("database down")
	list, known := r.list(ctx, modelCaller)
	if !known || len(list) != 1 || list[0].ID != "kept" {
		t.Fatalf("list after a flush and a database error = %v known=%v, want the stale list", list, known)
	}
}
