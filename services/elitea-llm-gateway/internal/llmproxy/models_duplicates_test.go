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
	"log/slog"
	"strings"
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
