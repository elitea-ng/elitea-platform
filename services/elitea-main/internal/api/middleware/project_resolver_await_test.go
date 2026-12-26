package middleware

// The first request of a new account. The resolver that refuses a caller with
// no personal project waits, within a bound, for the creation it just asked
// for, and resolves again. These tests use a fake ensurer that reports
// completion the way personalproject.Ensurer does: one channel per user,
// shared by every concurrent caller, closed when the creation ends.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const awaitUserID = "00000000-0000-0000-0000-000000000005"

// startedFake is an ensurer that can report completion.
type startedFake struct {
	mu       sync.Mutex
	channels map[objectids.UserID]chan struct{}
	started  int  // creations begun (one per user while one runs)
	asked    int  // EnsureStarted calls, joiners included
	refuse   bool // answer nil, as a full queue does
}

func (e *startedFake) EnsureAsync(userID objectids.UserID) { _ = e.EnsureStarted(userID) }

func (e *startedFake) EnsureStarted(userID objectids.UserID) <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked++
	if e.refuse {
		return nil
	}
	if e.channels == nil {
		e.channels = map[objectids.UserID]chan struct{}{}
	}
	if existing, ok := e.channels[userID]; ok {
		return existing
	}
	done := make(chan struct{})
	e.channels[userID] = done
	e.started++
	return done
}

// finish ends the creation for a user, as the ensurer's worker does.
func (e *startedFake) finish(userID objectids.UserID) {
	e.mu.Lock()
	done := e.channels[userID]
	delete(e.channels, userID)
	e.mu.Unlock()
	if done != nil {
		close(done)
	}
}

func (e *startedFake) counts() (started, asked int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started, e.asked
}

// creatingPool answers "no project" until created is set, then the project.
func creatingPool(t *testing.T, created *atomic.Bool, queries *atomic.Int64) func(string, ...any) pgx.Row {
	t.Helper()
	return func(sql string, _ ...any) pgx.Row {
		queries.Add(1)
		switch {
		case strings.Contains(sql, "FROM centry.project"):
			if created.Load() {
				return fakeRow{vals: []any{pid(77)}}
			}
			return fakeRow{err: pgx.ErrNoRows}
		case strings.Contains(sql, "project_user_role"):
			return fakeRow{vals: []any{true}}
		case strings.Contains(sql, "FROM auth_core__user"):
			return fakeRow{vals: []any{"person@example.test"}}
		}
		t.Fatalf("unexpected query: %s", sql)
		return nil
	}
}

type awaitResult struct {
	id     objectids.ProjectID
	waited bool
	err    error
}

func awaitIn(r *DBPersonalProjectResolver, ctx context.Context) chan awaitResult {
	out := make(chan awaitResult, 1)
	go func() {
		id, waited, err := r.PersonalProjectIDAwaiting(ctx, awaitUserID)
		out <- awaitResult{id, waited, err}
	}()
	return out
}

func receive(t *testing.T, ch chan awaitResult) awaitResult {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("the lookup did not return")
		return awaitResult{}
	}
}

func newAwaitingResolver(t *testing.T, ensurer *startedFake, created *atomic.Bool, queries *atomic.Int64, wait time.Duration) *DBPersonalProjectResolver {
	t.Helper()
	resolver := newResolver(creatingPool(t, created, queries)).WithPersonalProjectEnsurer(ensurer)
	resolver.wait = wait
	return resolver
}

func TestFirstRequestWaitsForThePersonalProjectAndGetsIt(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)

	result := awaitIn(resolver, callerContext(awaitUserID))
	select {
	case <-result:
		t.Fatal("the lookup returned before the creation ended")
	case <-time.After(50 * time.Millisecond):
	}

	created.Store(true)
	ensurer.finish(objectids.UserIDFromTestNumber(5))

	got := receive(t, result)
	if got.err != nil || got.id != pid(77) || !got.waited {
		t.Fatalf("got (%s, waited=%v, %v), want (77, true, nil)", got.id, got.waited, got.err)
	}
}

func TestFirstRequestThatOutlastsTheBoundIsRefusedAndTheCreationGoesOn(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, 20*time.Millisecond)

	got := receive(t, awaitIn(resolver, callerContext(awaitUserID)))
	if got.err != nil || got.id.Valid() || !got.waited {
		t.Fatalf("got (%s, waited=%v, %v), want (none, true, nil)", got.id, got.waited, got.err)
	}
	// The creation was not cancelled: it is still the one running, and a
	// later request joins it rather than starting another.
	if started, _ := ensurer.counts(); started != 1 {
		t.Fatalf("creations started = %d, want 1", started)
	}
	ensurer.mu.Lock()
	_, running := ensurer.channels[objectids.UserIDFromTestNumber(5)]
	ensurer.mu.Unlock()
	if !running {
		t.Fatal("the creation was ended by the refused request")
	}
}

func TestFirstRequestWhoseCreationFailedIsRefusedWithoutStartingAnother(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)

	result := awaitIn(resolver, callerContext(awaitUserID))
	time.Sleep(20 * time.Millisecond)
	ensurer.finish(objectids.UserIDFromTestNumber(5)) // ended, nothing created

	got := receive(t, result)
	if got.err != nil || got.id.Valid() || !got.waited {
		t.Fatalf("got (%s, waited=%v, %v), want (none, true, nil)", got.id, got.waited, got.err)
	}
	if started, asked := ensurer.counts(); started != 1 || asked != 1 {
		t.Fatalf("started=%d asked=%d, want 1 and 1: the read after the wait must not ask again", started, asked)
	}
}

func TestACallerThatCannotHaveAPersonalProjectDoesNotWait(t *testing.T) {
	for name, principal := range map[string]auth.User{
		"token id":                      {ID: objectids.TokenIDFromTestNumber(5).String(), TokenID: objectids.TokenIDFromTestNumber(5).String(), AuthType: "token"},
		"principal for another account": {ID: objectids.TokenIDFromTestNumber(6).String(), UserID: objectids.UserIDFromTestNumber(6).String()},
		"no principal":                  {},
	} {
		var created atomic.Bool
		var queries atomic.Int64
		ensurer := &startedFake{}
		resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)
		ctx := auth.ContextWithUser(context.Background(), principal)
		if name == "no principal" {
			ctx = context.Background()
		}

		got := receive(t, awaitIn(resolver, ctx))
		if got.err != nil || got.id.Valid() || got.waited {
			t.Fatalf("%s: got (%s, waited=%v, %v), want (none, false, nil)", name, got.id, got.waited, got.err)
		}
		if _, asked := ensurer.counts(); asked != 0 {
			t.Fatalf("%s: the ensurer was asked %d times, want 0", name, asked)
		}
	}
}

func TestACallerTheEnsurerRefusesToQueueDoesNotWait(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{refuse: true}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)

	got := receive(t, awaitIn(resolver, callerContext(awaitUserID)))
	if got.err != nil || got.id.Valid() || got.waited {
		t.Fatalf("got (%s, waited=%v, %v), want (none, false, nil)", got.id, got.waited, got.err)
	}
}

func TestAnEnsurerThatCannotReportCompletionIsNotWaitedOn(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &recordingEnsurer{}
	resolver := newResolver(creatingPool(t, &created, &queries)).WithPersonalProjectEnsurer(ensurer)
	resolver.wait = time.Minute

	got := receive(t, awaitIn(resolver, callerContext(awaitUserID)))
	if got.err != nil || got.id.Valid() || got.waited {
		t.Fatalf("got (%s, waited=%v, %v), want (none, false, nil)", got.id, got.waited, got.err)
	}
	if calls := ensurer.calls(); len(calls) != 1 {
		t.Fatalf("ensurer asked %v, want one request for the creation", calls)
	}
}

func TestParallelFirstRequestsShareOneCreationAndPollNothingWhileWaiting(t *testing.T) {
	const callers = 25
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)

	results := make([]chan awaitResult, callers)
	for i := range results {
		results[i] = awaitIn(resolver, callerContext(awaitUserID))
	}
	// Every caller has asked and is parked on the channel.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, asked := ensurer.counts(); asked == callers {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the callers never all asked for the creation")
		}
		time.Sleep(time.Millisecond)
	}
	// A waiting caller costs no query: the count must not move while they wait.
	before := queries.Load()
	time.Sleep(50 * time.Millisecond)
	if after := queries.Load(); after != before {
		t.Fatalf("queries moved from %d to %d while the callers waited", before, after)
	}

	created.Store(true)
	ensurer.finish(objectids.UserIDFromTestNumber(5))
	for i, result := range results {
		if got := receive(t, result); got.err != nil || got.id != pid(77) {
			t.Fatalf("caller %d got (%s, %v), want (77, nil)", i, got.id, got.err)
		}
	}
	if started, _ := ensurer.counts(); started != 1 {
		t.Fatalf("creations started = %d, want 1", started)
	}
}

func TestFirstRequestCancelledWhileWaitingReturnsAtOnceAndLeavesTheCreation(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)

	ctx, cancel := context.WithCancel(callerContext(awaitUserID))
	result := awaitIn(resolver, ctx)
	time.Sleep(20 * time.Millisecond)
	cancel()

	got := receive(t, result)
	if got.err != nil || got.id.Valid() || !got.waited {
		t.Fatalf("got (%s, waited=%v, %v), want (none, true, nil)", got.id, got.waited, got.err)
	}
	ensurer.mu.Lock()
	_, running := ensurer.channels[objectids.UserIDFromTestNumber(5)]
	ensurer.mu.Unlock()
	if !running {
		t.Fatal("cancelling the request ended the creation")
	}
}

// PersonalProjectID, the reader every other caller uses, never waits: for them
// "no project" is a normal answer.
func TestPersonalProjectIDStillAnswersAtOnce(t *testing.T) {
	var created atomic.Bool
	var queries atomic.Int64
	ensurer := &startedFake{}
	resolver := newAwaitingResolver(t, ensurer, &created, &queries, time.Minute)

	id, err := resolver.PersonalProjectID(callerContext(awaitUserID), awaitUserID)
	if err != nil || id.Valid() {
		t.Fatalf("got (%s, %v), want (none, nil)", id, err)
	}
	if started, _ := ensurer.counts(); started != 1 {
		t.Fatalf("creations started = %d, want 1", started)
	}
}

// The edge, end to end over the resolver: the first request of a new account
// is admitted once the creation ends, and one that outlasts the bound gets the
// refusal it always got.
func TestEdgeProjectOfAFirstRequest(t *testing.T) {
	user := auth.User{ID: awaitUserID, UserID: awaitUserID}
	run := func(t *testing.T, wait time.Duration, finish bool) (*httptest.ResponseRecorder, objectids.ProjectID, bool) {
		t.Helper()
		var created atomic.Bool
		var queries atomic.Int64
		ensurer := &startedFake{}
		resolver := newAwaitingResolver(t, ensurer, &created, &queries, wait)
		if finish {
			go func() {
				for {
					if _, asked := ensurer.counts(); asked > 0 {
						created.Store(true)
						ensurer.finish(objectids.UserIDFromTestNumber(5))
						return
					}
					time.Sleep(time.Millisecond)
				}
			}()
		}
		req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		rec := httptest.NewRecorder()
		id, ok := resolveEdgeProject(callerContext(awaitUserID), rec, req, ProjectConfig{Resolver: resolver}, user)
		return rec, id, ok
	}

	t.Run("admitted when the creation ends in time", func(t *testing.T) {
		rec, id, ok := run(t, time.Minute, true)
		if !ok || id != pid(77) {
			t.Fatalf("got (%s, %v, status %d), want project 77 admitted", id, ok, rec.Code)
		}
	})
	t.Run("refused as before when it outlasts the bound", func(t *testing.T) {
		rec, _, ok := run(t, 20*time.Millisecond, false)
		if ok || rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), codeProjectNotResolved) {
			t.Fatalf("got ok=%v status=%d body=%s, want the 400 project_not_resolved", ok, rec.Code, rec.Body.String())
		}
	})
}
