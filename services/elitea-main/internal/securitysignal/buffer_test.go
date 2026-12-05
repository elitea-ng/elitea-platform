package securitysignal

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// bufferTx is a transaction that only commits or rolls back.
type bufferTx struct{ pgx.Tx }

func (bufferTx) Commit(context.Context) error   { return nil }
func (bufferTx) Rollback(context.Context) error { return nil }

// bufferDB opens bufferTx transactions.
type bufferDB struct{}

func (bufferDB) Begin(context.Context) (pgx.Tx, error) { return bufferTx{}, nil }

// fakeBatchIngester records what it stores; block (when set) holds every
// call until it is closed, fail fails every call.
type fakeBatchIngester struct {
	mu     sync.Mutex
	stored []Input
	calls  int
	block  chan struct{}
	// ignoreCtx keeps a blocked call blocked when its context ends (a
	// write that commits after the deadline).
	ignoreCtx bool
	fail      error
	// batches are the stored batches' types, one slice per call.
	batches [][]string
	// entered is signalled (without blocking) at each call.
	entered chan struct{}
}

func (f *fakeBatchIngester) IngestBatch(ctx context.Context, _ pgx.Tx, inputs []Input) ([]BatchResult, error) {
	if f.entered != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
	}
	if f.block != nil {
		if f.ignoreCtx {
			<-f.block
		} else {
			select {
			case <-f.block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail != nil {
		return nil, f.fail
	}
	f.stored = append(f.stored, inputs...)
	types := make([]string, len(inputs))
	for n, in := range inputs {
		types[n] = in.Type
	}
	f.batches = append(f.batches, types)
	return make([]BatchResult, len(inputs)), nil
}

func (f *fakeBatchIngester) snapshot() []Input {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Input(nil), f.stored...)
}

// manualTicker is the clock seam: the test ticks it.
type manualTicker struct{ c chan time.Time }

func newManualTicker() *manualTicker { return &manualTicker{c: make(chan time.Time, 1)} }

func (m *manualTicker) seam(time.Duration) (<-chan time.Time, func()) { return m.c, func() {} }

func droppedCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricDropped {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				if dp.Attributes.Len() != 1 {
					t.Fatalf("dropped counter has labels %v, want reason only", dp.Attributes.ToSlice())
				}
				reason, _ := dp.Attributes.Value("reason")
				out[reason.AsString()] += dp.Value
			}
		}
	}
	return out
}

func newTestBuffer(t *testing.T, ing BatchIngester, cfg BufferConfig) (*Buffer, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	cfg.Ingester, cfg.DB = ing, bufferDB{}
	cfg.Meter = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	if cfg.Ticker == nil {
		cfg.Ticker = newManualTicker().seam
	}
	b, err := NewBuffer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// These tests are about the budgets: each pre-authentication offer
	// takes its own entry. The aggregation table in front of the
	// pre-authentication budget has its own tests (preauth_test.go).
	b.preauth = nil
	return b, reader
}

func bufferedInput(signalType string) Input {
	in := validInput()
	in.Type = signalType
	return in
}

func TestBufferBudgetsHaveDefaultsAndALowerBound(t *testing.T) {
	b, _ := newTestBuffer(t, &fakeBatchIngester{}, BufferConfig{})
	if b.Capacity(BudgetAuthenticated) != DefaultAuthenticatedBudget || b.Capacity(BudgetPreAuth) != DefaultPreAuthBudget {
		t.Fatalf("defaults: authenticated %d, pre-auth %d", b.Capacity(BudgetAuthenticated), b.Capacity(BudgetPreAuth))
	}
	b, _ = newTestBuffer(t, &fakeBatchIngester{}, BufferConfig{AuthenticatedBudget: 1, PreAuthBudget: -5})
	if b.Capacity(BudgetAuthenticated) != MinBufferBudget || b.Capacity(BudgetPreAuth) != MinBufferBudget {
		t.Fatalf("lower bound: authenticated %d, pre-auth %d", b.Capacity(BudgetAuthenticated), b.Capacity(BudgetPreAuth))
	}
	if _, err := NewBuffer(BufferConfig{}); !errors.Is(err, ErrBufferConfig) {
		t.Fatalf("no ingester: %v", err)
	}
}

// Acceptance (1): with an ingester that never returns, 1 000 refused
// requests each return inside the handler deadline and the dropped counter
// equals the overflow.
func TestBufferRefusedRequestsNeverWaitForAStuckIngester(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(ing.block)
	b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, Batch: 16})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)

	var accepted atomic.Int64
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b.Offer(BudgetPreAuth, bufferedInput("access.authn_failed")) {
			accepted.Add(1)
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	srv := httptest.NewServer(http.TimeoutHandler(handler, 200*time.Millisecond, "deadline"))
	defer srv.Close()

	const requests = 1000
	for n := range requests {
		started := time.Now()
		resp, err := srv.Client().Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("request %d: status %d (the handler deadline passed)", n, resp.StatusCode)
		}
		if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
			t.Fatalf("request %d took %v", n, elapsed)
		}
	}
	got := droppedCounts(t, reader)
	overflow := requests - accepted.Load()
	if got[DropBufferFullPreAuth] != overflow || overflow == 0 {
		t.Fatalf("dropped %v, overflow %d", got, overflow)
	}
	// At most the budget plus the one batch the stuck drain holds.
	if max := int64(MinBufferBudget + 16); accepted.Load() > max {
		t.Fatalf("accepted %d, more than the budget and one batch (%d)", accepted.Load(), max)
	}
}

// Acceptance (2): while the pre-authentication budget is full and
// dropping, an authenticated access.cross_tenant is accepted and ingested,
// before the pre-authentication flood.
func TestBufferAuthenticatedBudgetSurvivesAPreAuthFlood(t *testing.T) {
	ing := &fakeBatchIngester{}
	ticker := newManualTicker()
	b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, Batch: 8, Ticker: ticker.seam})
	// Not running yet: the pre-auth budget fills and drops.
	for range 3 * MinBufferBudget {
		b.Offer(BudgetPreAuth, bufferedInput("access.authn_failed"))
	}
	if got := droppedCounts(t, reader)[DropBufferFullPreAuth]; got != 2*MinBufferBudget {
		t.Fatalf("pre-auth dropped %d, want %d", got, 2*MinBufferBudget)
	}
	cross := bufferedInput("access.cross_tenant")
	if !b.Offer(BudgetAuthenticated, cross) {
		t.Fatal("the authenticated signal was dropped while the pre-auth budget was full")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	if err := b.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	stored := ing.snapshot()
	if len(stored) != MinBufferBudget+1 {
		t.Fatalf("stored %d, want %d", len(stored), MinBufferBudget+1)
	}
	if stored[0].EventID != cross.EventID || stored[0].Type != "access.cross_tenant" {
		t.Fatalf("the first stored signal is %s, want the authenticated access.cross_tenant", stored[0].Type)
	}
	if got := droppedCounts(t, reader); got[DropBufferFullAuthed] != 0 {
		t.Fatalf("authenticated drops: %v", got)
	}
}

func TestBufferFullBudgetDropsTheNewEntryAndKeepsTheOld(t *testing.T) {
	for _, budget := range []Budget{BudgetPreAuth, BudgetAuthenticated} {
		ing := &fakeBatchIngester{}
		b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, AuthenticatedBudget: MinBufferBudget})
		var kept []string
		for range MinBufferBudget {
			in := bufferedInput("access.authn_failed")
			kept = append(kept, in.EventID)
			if !b.Offer(budget, in) {
				t.Fatal("refused below the budget")
			}
		}
		if b.Offer(budget, bufferedInput("access.authn_failed")) {
			t.Fatal("accepted above the budget")
		}
		want := DropBufferFullPreAuth
		if budget == BudgetAuthenticated {
			want = DropBufferFullAuthed
		}
		if got := droppedCounts(t, reader); got[want] != 1 || len(got) != 1 {
			t.Fatalf("budget %d: dropped %v, want %s once", budget, got, want)
		}
		go b.Run(context.Background())
		if err := b.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		stored := ing.snapshot()
		if len(stored) != len(kept) {
			t.Fatalf("stored %d, want the %d accepted", len(stored), len(kept))
		}
		for n, in := range stored {
			if in.EventID != kept[n] {
				t.Fatalf("entry %d is %s, want %s (an accepted entry was evicted)", n, in.EventID, kept[n])
			}
		}
	}
}

// Acceptance (3): Offer allocates at most a fixed amount per call when full.
func TestBufferOfferDoesNotAllocateWhenFull(t *testing.T) {
	b, _ := newTestBuffer(t, &fakeBatchIngester{}, BufferConfig{PreAuthBudget: MinBufferBudget, AuthenticatedBudget: MinBufferBudget})
	in := bufferedInput("access.authn_failed")
	for range MinBufferBudget {
		b.Offer(BudgetPreAuth, in)
		b.Offer(BudgetAuthenticated, in)
	}
	for _, budget := range []Budget{BudgetPreAuth, BudgetAuthenticated} {
		if allocs := testing.AllocsPerRun(1000, func() { b.Offer(budget, in) }); allocs > 0 {
			t.Fatalf("budget %d: Offer allocates %.1f per call when full", budget, allocs)
		}
	}
	// The hot (accepting) path allocates nothing either.
	b2, _ := newTestBuffer(t, &fakeBatchIngester{}, BufferConfig{PreAuthBudget: 2048})
	if allocs := testing.AllocsPerRun(1000, func() { b2.Offer(BudgetPreAuth, in) }); allocs > 0 {
		t.Fatalf("Offer allocates %.1f per accepted call", allocs)
	}
}

func BenchmarkBufferOfferFull(b *testing.B) {
	buf, err := NewBuffer(BufferConfig{Ingester: &fakeBatchIngester{}, DB: bufferDB{}})
	if err != nil {
		b.Fatal(err)
	}
	in := bufferedInput("access.authn_failed")
	for buf.Offer(BudgetPreAuth, in) {
	}
	b.ReportAllocs()
	for b.Loop() {
		buf.Offer(BudgetPreAuth, in)
	}
}

// Acceptance (4): a drain with a failing ingester leaves the buffer bounded
// and counts ingest_error per entry; nothing of an entry is logged.
func TestBufferFailingIngestDropsAndCountsPerEntry(t *testing.T) {
	var logs bytes.Buffer
	ing := &fakeBatchIngester{fail: errors.New("database is down")}
	ticker := newManualTicker()
	b, reader := newTestBuffer(t, ing, BufferConfig{
		PreAuthBudget: MinBufferBudget, AuthenticatedBudget: MinBufferBudget, Batch: 10, Ticker: ticker.seam,
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	const offered = 5 * MinBufferBudget
	secret := "client-198.51.100.7"
	for range offered {
		in := bufferedInput("access.authn_failed")
		in.ClientKey = secret
		b.Offer(BudgetPreAuth, in)
		if n := b.Len(BudgetPreAuth); n > MinBufferBudget {
			t.Fatalf("buffer holds %d, above its budget", n)
		}
	}
	if err := b.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	got := droppedCounts(t, reader)
	if got[DropIngestError]+got[DropBufferFullPreAuth] != offered || got[DropIngestError] == 0 {
		t.Fatalf("dropped %v, want ingest_error and buffer_full_preauth to add up to %d", got, offered)
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), "access.authn_failed") {
		t.Fatalf("the log names an entry: %s", logs.String())
	}
}

// Acceptance (5): shutdown drains within the deadline and loses nothing
// that was accepted (run with -race).
func TestBufferShutdownDrainsEverythingAccepted(t *testing.T) {
	ing := &fakeBatchIngester{}
	b, reader := newTestBuffer(t, ing, BufferConfig{Batch: 7})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	var accepted []string
	for range 500 {
		in := bufferedInput("access.cross_tenant")
		if b.Offer(BudgetAuthenticated, in) {
			accepted = append(accepted, in.EventID)
		}
	}
	shutdown, done := context.WithTimeout(context.Background(), DefaultBufferShutdown)
	defer done()
	started := time.Now()
	if err := b.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > DefaultBufferShutdown {
		t.Fatalf("shutdown took %v", elapsed)
	}
	stored := map[string]bool{}
	for _, in := range ing.snapshot() {
		stored[in.EventID] = true
	}
	for _, id := range accepted {
		if !stored[id] {
			t.Fatalf("accepted entry %s was lost", id)
		}
	}
	if b.Offer(BudgetAuthenticated, bufferedInput("access.cross_tenant")) {
		t.Fatal("an offer after shutdown was accepted")
	}
	if got := droppedCounts(t, reader); got[DropClosed] != 1 || got[DropShutdownDeadline] != 0 {
		t.Fatalf("dropped %v", got)
	}
}

func TestBufferShutdownDeadlineCountsTheRemainder(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	b, reader := newTestBuffer(t, ing, BufferConfig{Batch: 4})
	go b.Run(context.Background())
	for range 10 {
		b.Offer(BudgetAuthenticated, bufferedInput("access.cross_tenant"))
	}
	<-ing.entered // the drain holds one batch of 4 in a stuck transaction
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := b.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown: %v", err)
	}
	// The deadline cancelled the stuck transaction: it ends on its own, so
	// its connection is returned before the pool closes.
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stuck write was not cancelled at the deadline")
	}
	close(ing.block)
	if got := droppedCounts(t, reader); got[DropShutdownDeadline] != 10 {
		t.Fatalf("dropped %v, want the 10 held entries as shutdown_deadline", got)
	}
	// A second call counts nothing again.
	_ = b.Shutdown(ctx)
	if got := droppedCounts(t, reader); got[DropShutdownDeadline] != 10 {
		t.Fatalf("dropped %v after a second shutdown", got)
	}
}

// A batch whose write commits after the deadline is not reported lost.
func TestBufferShutdownDeadlineDoesNotCountACommittedBatch(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), ignoreCtx: true, entered: make(chan struct{}, 1)}
	b, reader := newTestBuffer(t, ing, BufferConfig{Batch: 4})
	for range 10 {
		b.Offer(BudgetAuthenticated, bufferedInput("access.cross_tenant"))
	}
	go b.Run(context.Background())
	<-ing.entered
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := b.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown: %v", err)
	}
	close(ing.block) // the write commits after the deadline
	<-b.done
	if n := len(ing.snapshot()); n != 4 {
		t.Fatalf("stored %d, want the batch of 4", n)
	}
	if got := droppedCounts(t, reader); got[DropShutdownDeadline] != 6 {
		t.Fatalf("dropped %v, want only the 6 queued entries", got)
	}
}

// The two budgets never share a batch: a failing pre-authentication batch
// cannot take an authenticated signal with it.
func TestBufferBudgetsNeverShareABatch(t *testing.T) {
	ing := &fakeBatchIngester{}
	b, _ := newTestBuffer(t, ing, BufferConfig{Batch: 8})
	for range 5 {
		b.Offer(BudgetPreAuth, bufferedInput("access.authn_failed"))
		b.Offer(BudgetAuthenticated, bufferedInput("access.cross_tenant"))
	}
	if err := b.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	ing.mu.Lock()
	defer ing.mu.Unlock()
	if len(ing.batches) != 2 {
		t.Fatalf("batches %v, want one per budget", ing.batches)
	}
	for _, batch := range ing.batches {
		for _, typ := range batch {
			if typ != batch[0] {
				t.Fatalf("a batch mixes the budgets: %v", batch)
			}
		}
	}
	if ing.batches[0][0] != "access.cross_tenant" {
		t.Fatalf("the authenticated batch is not first: %v", ing.batches)
	}
}

// A Budget value other than the two goes to the pre-authentication queue
// and is counted with its reason.
func TestBufferUnknownBudgetIsPreAuth(t *testing.T) {
	b, reader := newTestBuffer(t, &fakeBatchIngester{}, BufferConfig{PreAuthBudget: MinBufferBudget})
	for range MinBufferBudget + 1 {
		b.Offer(Budget(3), bufferedInput("access.authn_failed"))
	}
	if b.Len(BudgetPreAuth) != MinBufferBudget || b.Len(BudgetAuthenticated) != 0 || b.Capacity(Budget(3)) != MinBufferBudget {
		t.Fatalf("pre-auth %d, authenticated %d", b.Len(BudgetPreAuth), b.Len(BudgetAuthenticated))
	}
	if got := droppedCounts(t, reader); got[DropBufferFullPreAuth] != 1 || len(got) != 1 {
		t.Fatalf("dropped %v", got)
	}
}

func TestBufferDrainsOnTheTickAndOnAWake(t *testing.T) {
	ing := &fakeBatchIngester{entered: make(chan struct{}, 1)}
	ticker := newManualTicker()
	b, _ := newTestBuffer(t, ing, BufferConfig{Ticker: ticker.seam})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	b.Offer(BudgetAuthenticated, bufferedInput("access.cross_tenant"))
	select {
	case <-ing.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("an offer did not wake the drain")
	}
	ticker.c <- time.Now() // a tick with nothing held writes nothing
	if err := b.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(ing.snapshot()); n != 1 {
		t.Fatalf("stored %d", n)
	}
}

// Acceptance (6): the race detector is clean under 64 concurrent offerers,
// with the drain running and a shutdown in the middle.
func TestBufferConcurrentOfferers(t *testing.T) {
	ing := &fakeBatchIngester{}
	b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, AuthenticatedBudget: 256, Batch: 32})
	go b.Run(context.Background())
	var (
		wg       sync.WaitGroup
		accepted atomic.Int64
		offered  atomic.Int64
	)
	for g := range 64 {
		wg.Go(func() {
			budget := Budget(g % 2)
			for range 200 {
				offered.Add(1)
				in := Input{EventID: uuid.NewString(), Type: "access.cross_tenant"}
				if b.Offer(budget, in) {
					accepted.Add(1)
				}
			}
		})
	}
	time.Sleep(5 * time.Millisecond)
	if err := b.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	got := droppedCounts(t, reader)
	if int64(len(ing.snapshot())) != accepted.Load() {
		t.Fatalf("stored %d, accepted %d", len(ing.snapshot()), accepted.Load())
	}
	if lost := got[DropBufferFullPreAuth] + got[DropBufferFullAuthed] + got[DropClosed]; lost+accepted.Load() != offered.Load() {
		t.Fatalf("offered %d = accepted %d + dropped %v does not add up", offered.Load(), accepted.Load(), got)
	}
}
