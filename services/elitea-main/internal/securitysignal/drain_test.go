package securitysignal

// The gateway signal drain (E1.8, #2349) with a fake fetcher, fake messages
// and a fake ingester: every refusal class is terminated with its counted
// reason and logged without content, a transient failure is nak'd with the
// 5 s to 60 s backoff and ingested on a later pass, a fault on Main's side
// pauses the drain with nothing lost or counted twice, the ack follows the
// commit, and a batch in flight at shutdown is finished.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var drainNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// events is a shared, ordered record of what the fakes saw.
type events struct {
	mu  sync.Mutex
	all []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	e.all = append(e.all, s)
	e.mu.Unlock()
}

func (e *events) list() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.all)
}

type fakeMsg struct {
	id        string
	subject   string
	header    nats.Header
	data      []byte
	delivered uint64
	ev        *events

	mu       sync.Mutex
	settled  string
	nakDelay time.Duration
}

func (m *fakeMsg) Subject() string      { return m.subject }
func (m *fakeMsg) Headers() nats.Header { return m.header }
func (m *fakeMsg) Data() []byte         { return m.data }
func (m *fakeMsg) settle(s string) error {
	m.mu.Lock()
	m.settled = s
	m.mu.Unlock()
	m.ev.add(s + ":" + m.id)
	return nil
}
func (m *fakeMsg) Ack() error { return m.settle("ack") }
func (m *fakeMsg) NakWithDelay(d time.Duration) error {
	m.mu.Lock()
	m.nakDelay = d
	m.mu.Unlock()
	return m.settle("nak")
}
func (m *fakeMsg) InProgress() error { m.ev.add("inprogress:" + m.id); return nil }
func (m *fakeMsg) Term() error       { return m.settle("term") }
func (m *fakeMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: m.delivered}, nil
}
func (m *fakeMsg) state() (string, time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settled, m.nakDelay
}

// testGatewayKeys is a GatewayKeySource that can lose its key.
type testGatewayKeys struct {
	mu   sync.Mutex
	pub  ed25519.PublicKey
	gone bool
}

func (k *testGatewayKeys) GatewayVerifyKeys() ([]GatewayPublicKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gone {
		return nil, errors.New("no key")
	}
	return []GatewayPublicKey{{ID: "gw-1", Key: k.pub}}, nil
}

func (k *testGatewayKeys) setGone(g bool) { k.mu.Lock(); k.gone = g; k.mu.Unlock() }

var drainSigningKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))

// signedMsg builds a message as the gateway publishes it.
func signedMsg(ev *events, n int, mutate func(body string) string) *fakeMsg {
	id := fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", n)
	body := `{"v":1,"event_id":"` + id + `","type":"content.prompt_injection","disposition":"blocked","project_id":"00000000-0000-0000-0000-000000000042","time":"` +
		drainNow.Add(-time.Minute).Format(time.RFC3339Nano) + `","origin":"server"}`
	if mutate != nil {
		body = mutate(body)
	}
	subject := GatewaySignalSubject("content.prompt_injection")
	sig := ed25519.Sign(drainSigningKey, FrameSignedBytes("gw-1", subject, id, []byte(body)))
	h := nats.Header{}
	h.Set(HeaderEventID, id)
	h.Set(HeaderSignatureKeyID, "gw-1")
	h.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(sig))
	return &fakeMsg{id: id, subject: subject, header: h, data: []byte(body), delivered: 1, ev: ev}
}

// fakeIngester stores each event id once, like the ledger.
type fakeIngester struct {
	mu       sync.Mutex
	ev       *events
	keyGone  bool
	failNext int
	reject   map[string]string // event id -> reason
	// badRow is an event id whose row the database refuses (a check
	// constraint): a transaction holding it fails as a whole.
	badRow string
	stored map[string]int
	block  chan struct{}
}

func newFakeIngester(ev *events) *fakeIngester {
	return &fakeIngester{ev: ev, reject: map[string]string{}, stored: map[string]int{}}
}

func (f *fakeIngester) DigestKeyReady() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.keyGone
}

func (f *fakeIngester) IngestBatch(ctx context.Context, _ pgx.Tx, inputs []Input) ([]BatchResult, error) {
	if f.block != nil {
		<-f.block
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ev.add("ingest")
	if f.failNext > 0 {
		f.failNext--
		return nil, errors.New("database unavailable")
	}
	for _, in := range inputs {
		if f.badRow != "" && in.EventID == f.badRow {
			return nil, fmt.Errorf("insert signal: %w", &pgconn.PgError{Code: "23514", Message: "violates check constraint"})
		}
	}
	out := make([]BatchResult, len(inputs))
	for n, in := range inputs {
		if reason, ok := f.reject[in.EventID]; ok {
			out[n].Err = reject(reason, errors.New("refused"))
			continue
		}
		f.stored[in.EventID]++
		out[n].Outcome.Duplicate = f.stored[in.EventID] > 1
	}
	return out, nil
}

func (f *fakeIngester) storedOnce(t *testing.T, ids ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		if f.stored[id] != 1 {
			t.Errorf("%s offered %d times to a successful ingest, want 1", id, f.stored[id])
		}
	}
}

type fakeTx struct {
	pgx.Tx
	ev *events
}

func (t fakeTx) Commit(context.Context) error   { t.ev.add("commit"); return nil }
func (t fakeTx) Rollback(context.Context) error { t.ev.add("rollback"); return nil }

type fakeDB struct{ ev *events }

func (d fakeDB) Begin(context.Context) (pgx.Tx, error) {
	d.ev.add("begin")
	return fakeTx{ev: d.ev}, nil
}

// queueFetcher hands out batches, then idles.
type queueFetcher struct {
	mu      sync.Mutex
	batches [][]DrainMessage
	fetches int
	err     error
	// partial is handed out with errPartial on the next fetch.
	partial    []DrainMessage
	errPartial error
}

func (q *queueFetcher) push(msgs ...DrainMessage) {
	q.mu.Lock()
	q.batches = append(q.batches, msgs)
	q.mu.Unlock()
}

func (q *queueFetcher) Fetch(ctx context.Context) ([]DrainMessage, error) {
	q.mu.Lock()
	q.fetches++
	if q.partial != nil {
		b, err := q.partial, q.errPartial
		q.partial = nil
		q.mu.Unlock()
		return b, err
	}
	if q.err != nil {
		err := q.err
		q.mu.Unlock()
		return nil, err
	}
	if len(q.batches) > 0 {
		b := q.batches[0]
		q.batches = q.batches[1:]
		q.mu.Unlock()
		return b, nil
	}
	q.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(2 * time.Millisecond):
		return nil, nil
	}
}

func (q *queueFetcher) fetchCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.fetches
}

type drainRig struct {
	ev      *events
	keys    *testGatewayKeys
	ing     *fakeIngester
	fetch   *queueFetcher
	drain   *Drain
	log     *bytes.Buffer
	logMu   *sync.Mutex
	verify  *SignatureVerifier
	sleeps  *[]time.Duration
	sleepMu sync.Mutex
}

func (r *drainRig) sleepList() []time.Duration {
	r.sleepMu.Lock()
	defer r.sleepMu.Unlock()
	return slices.Clone(*r.sleeps)
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func newDrainRig(t *testing.T) *drainRig {
	t.Helper()
	ev := &events{}
	r := &drainRig{
		ev: ev, keys: &testGatewayKeys{pub: drainSigningKey.Public().(ed25519.PublicKey)},
		ing: newFakeIngester(ev), fetch: &queueFetcher{}, log: &bytes.Buffer{}, logMu: &sync.Mutex{},
		sleeps: &[]time.Duration{},
	}
	logger := slog.New(slog.NewTextHandler(lockedWriter{mu: r.logMu, buf: r.log}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.verify = NewSignatureVerifier(VerifierConfig{Keys: r.keys, Logger: logger, Now: func() time.Time { return drainNow }})
	sleepMu := &r.sleepMu
	d, err := NewDrain(DrainConfig{
		Fetch: r.fetch, DB: fakeDB{ev: ev}, Ingester: r.ing, Verifier: r.verify, Logger: logger,
		Now: func() time.Time { return drainNow },
		Sleep: func(ctx context.Context, dur time.Duration) bool {
			sleepMu.Lock()
			*r.sleeps = append(*r.sleeps, dur)
			sleepMu.Unlock()
			select {
			case <-ctx.Done():
				return false
			case <-time.After(2 * time.Millisecond):
				return true
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.drain = d
	return r
}

func (r *drainRig) logText() string {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	return r.log.String()
}

// runUntil runs the drain until cond holds, then stops it and waits.
func (r *drainRig) runUntil(t *testing.T, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.drain.Run(ctx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("condition not reached; events %v counts %v", r.ev.list(), r.drain.Counts())
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestDrainIngestsAndAcksAfterTheCommit(t *testing.T) {
	r := newDrainRig(t)
	a, b := signedMsg(r.ev, 1, nil), signedMsg(r.ev, 2, nil)
	r.drain.process(context.Background(), []DrainMessage{a, b})
	want := []string{"inprogress:" + a.id, "inprogress:" + b.id, "begin", "ingest", "commit", "ack:" + a.id, "ack:" + b.id}
	if got := r.ev.list(); !slices.Equal(got, want) {
		t.Fatalf("events %v\nwant   %v (InProgress before the transaction, ack after the commit)", got, want)
	}
	if c := r.drain.Counts(); c["received/"] != 2 || c["ingested/"] != 2 {
		t.Fatalf("counts %v", c)
	}
	// A redelivery is acked as a duplicate.
	again := signedMsg(r.ev, 1, nil)
	r.drain.process(context.Background(), []DrainMessage{again})
	if c := r.drain.Counts(); c["duplicate/"] != 1 {
		t.Fatalf("counts %v, want one duplicate", c)
	}
	r.ing.storedOnce(t, b.id)
}

func TestDrainTerminatesEachRefusalWithItsReasonAndLogsNoContent(t *testing.T) {
	r := newDrainRig(t)
	const secret = "SECRET-PROMPT-TEXT"
	withSecret := func(body string) string {
		return strings.Replace(body, `"origin"`, `"note":"`+secret+`","origin"`, 1)
	}

	unsigned := signedMsg(r.ev, 1, withSecret)
	unsigned.header.Del(HeaderSignature)
	malformed := signedMsg(r.ev, 2, withSecret)
	malformed.header.Set(HeaderSignature, "rsa:"+secret)
	unknownKey := signedMsg(r.ev, 3, withSecret)
	unknownKey.header.Set(HeaderSignatureKeyID, "gw-9")
	badSig := signedMsg(r.ev, 4, withSecret)
	badSig.data = append(slices.Clone(badSig.data), ' ')
	undecodable := signedMsg(r.ev, 5, func(string) string { return `{"v":1,"note":"` + secret + `"` })
	expired := signedMsg(r.ev, 6, func(body string) string {
		return withSecret(strings.Replace(body, drainNow.Add(-time.Minute).Format(time.RFC3339Nano),
			drainNow.Add(-DefaultGatewaySignalMaxAge-gatewaySignalSkew-time.Second).Format(time.RFC3339Nano), 1))
	})
	future := signedMsg(r.ev, 7, func(body string) string {
		return withSecret(strings.Replace(body, drainNow.Add(-time.Minute).Format(time.RFC3339Nano),
			drainNow.Add(gatewaySignalSkew+time.Second).Format(time.RFC3339Nano), 1))
	})
	rejected := signedMsg(r.ev, 8, withSecret)
	// No gateway detector is registered until #2646: such a signal is
	// refused with the reason detector, permanently.
	r.ing.reject[rejected.id] = "detector"
	ok := signedMsg(r.ev, 9, withSecret)

	cases := []struct {
		msg    *fakeMsg
		reason string
	}{
		{unsigned, SignatureUnsigned}, {malformed, SignatureMalformed}, {unknownKey, SignatureUnknownKey},
		{badSig, SignatureBad}, {undecodable, DrainReasonDecode}, {expired, AgeExpired}, {future, AgeFuture},
		{rejected, DrainReasonRejectedPrefix + "detector"},
	}
	all := []DrainMessage{ok}
	for _, c := range cases {
		all = append(all, c.msg)
	}
	r.drain.process(context.Background(), all)
	counts := r.drain.Counts()
	for _, c := range cases {
		if s, _ := c.msg.state(); s != "term" {
			t.Errorf("%s: settled %q, want term", c.reason, s)
		}
		if counts["terminated/"+c.reason] != 1 {
			t.Errorf("terminated/%s = %d, want 1 (%v)", c.reason, counts["terminated/"+c.reason], counts)
		}
	}
	if s, _ := ok.state(); s != "ack" {
		t.Errorf("the good message beside them: %q, want ack (a refusal never stalls the batch)", s)
	}
	r.verify.FlushRefusalLog()
	log := r.logText()
	for _, leak := range []string{secret, unknownKey.header.Get(HeaderSignature), "gw-9"} {
		if strings.Contains(log, leak) {
			t.Errorf("the log holds message content %q:\n%s", leak, log)
		}
	}
	if !strings.Contains(log, "reason=detector") {
		t.Errorf("the ingest refusal is not logged with its reason:\n%s", log)
	}
}

func TestDrainRedeliverBackoffDoubles(t *testing.T) {
	want := map[uint64]time.Duration{0: 5 * time.Second, 1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second,
		4: 40 * time.Second, 5: 60 * time.Second, 6: 60 * time.Second, 1000: 60 * time.Second}
	for delivered, d := range want {
		if got := drainRedeliverDelay(delivered); got != d {
			t.Errorf("delivery %d: %v, want %v", delivered, got, d)
		}
	}
}

func TestDrainNaksATransientFailureWithBackoffAndIngestsItLater(t *testing.T) {
	r := newDrainRig(t)
	r.ing.failNext = 3
	for delivery, wantDelay := range map[uint64]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second} {
		m := signedMsg(r.ev, 1, nil)
		m.delivered = delivery
		r.drain.process(context.Background(), []DrainMessage{m})
		s, d := m.state()
		if s != "nak" || d != wantDelay {
			t.Errorf("delivery %d: %s after %v, want nak after %v", delivery, s, d, wantDelay)
		}
	}
	if got := r.ev.list(); !slices.Contains(got, "rollback") || slices.Contains(got, "commit") {
		t.Errorf("a failed batch: events %v, want a rollback and no commit", got)
	}
	m := signedMsg(r.ev, 1, nil)
	m.delivered = 4
	r.drain.process(context.Background(), []DrainMessage{m})
	if s, _ := m.state(); s != "ack" {
		t.Fatalf("the fourth delivery: %s, want ack", s)
	}
	r.ing.storedOnce(t, m.id)
	if c := r.drain.Counts(); c["nak/"+DrainReasonTransient] != 3 || c["ingested/"] != 1 {
		t.Fatalf("counts %v", c)
	}
}

func TestDrainPausesForMainSideFaultsAndResumes(t *testing.T) {
	for _, fault := range []string{DrainReasonGatewayKeyMissing, ReasonKeyMissing} {
		t.Run(fault, func(t *testing.T) {
			r := newDrainRig(t)
			set := func(gone bool) {
				if fault == DrainReasonGatewayKeyMissing {
					r.keys.setGone(gone)
				} else {
					r.ing.mu.Lock()
					r.ing.keyGone = gone
					r.ing.mu.Unlock()
				}
			}
			set(true)
			m := signedMsg(r.ev, 1, nil)
			r.fetch.push(m)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); r.drain.Run(ctx) }()
			deadline := time.Now().Add(5 * time.Second)
			for len(r.sleepList()) < 3 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if n := r.fetch.fetchCount(); n != 0 {
				t.Fatalf("a paused drain fetched %d times", n)
			}
			if r.drain.Paused() != fault {
				t.Fatalf("paused = %q, want %q", r.drain.Paused(), fault)
			}
			set(false)
			for s, _ := m.state(); s == "" && time.Now().Before(deadline); s, _ = m.state() {
				time.Sleep(time.Millisecond)
			}
			cancel()
			<-done
			if s, _ := m.state(); s != "ack" {
				t.Fatalf("after the fault cleared: %q, want ack", s)
			}
			r.ing.storedOnce(t, m.id)
			c := r.drain.Counts()
			if c["received/"] != 1 || c["ingested/"] != 1 || len(c) != 2 {
				t.Fatalf("counts %v: the paused message must be received and ingested once, nothing else", c)
			}
			if sl := r.sleepList(); sl[0] != DefaultDrainPauseInterval {
				t.Fatalf("pause recheck %v, want %v", sl[0], DefaultDrainPauseInterval)
			}
			log := r.logText()
			if strings.Count(log, "security signal drain paused") != 1 || strings.Count(log, "security signal drain resumed") != 1 {
				t.Fatalf("want one paused and one resumed line:\n%s", log)
			}
		})
	}
}

func TestDrainSeverityOverridesRefusalNaksAndPauses(t *testing.T) {
	r := newDrainRig(t)
	m := signedMsg(r.ev, 1, nil)
	r.ing.reject[m.id] = ReasonSeverityOverrides
	r.drain.process(context.Background(), []DrainMessage{m})
	if s, d := m.state(); s != "nak" || d != 5*time.Second {
		t.Fatalf("settled %s after %v, want nak after 5s (never terminated)", s, d)
	}
	if got := r.drain.mainSideFault(); got != ReasonSeverityOverrides {
		t.Fatalf("fault = %q, want the drain paused for the overrides", got)
	}
	// The pause ends after the interval; the redelivery is then ingested.
	r.drain.now = func() time.Time { return drainNow.Add(DefaultDrainPauseInterval) }
	if got := r.drain.mainSideFault(); got != "" {
		t.Fatalf("fault after the interval = %q", got)
	}
	delete(r.ing.reject, m.id)
	again := signedMsg(r.ev, 1, nil)
	again.delivered = 2
	r.drain.process(context.Background(), []DrainMessage{again})
	if s, _ := again.state(); s != "ack" {
		t.Fatalf("redelivery: %s, want ack", s)
	}
	r.ing.storedOnce(t, m.id)
}

func TestDrainKeyLostInsideABatchIsNakedNotTerminated(t *testing.T) {
	r := newDrainRig(t)
	r.keys.setGone(true)
	m := signedMsg(r.ev, 1, nil)
	r.drain.process(context.Background(), []DrainMessage{m})
	if s, _ := m.state(); s != "nak" {
		t.Fatalf("settled %s, want nak", s)
	}
	m2 := signedMsg(r.ev, 2, nil)
	r.keys.setGone(false)
	r.ing.reject[m2.id] = ReasonKeyMissing
	r.drain.process(context.Background(), []DrainMessage{m2})
	if s, _ := m2.state(); s != "nak" {
		t.Fatalf("ingest key_missing: settled %s, want nak", s)
	}
}

func TestDrainMaxAgeComesFromTheConfig(t *testing.T) {
	r := newDrainRig(t)
	r.drain.maxAge = time.Hour
	old := signedMsg(r.ev, 1, func(body string) string {
		return strings.Replace(body, drainNow.Add(-time.Minute).Format(time.RFC3339Nano),
			drainNow.Add(-2*time.Hour).Format(time.RFC3339Nano), 1)
	})
	r.drain.process(context.Background(), []DrainMessage{old})
	if s, _ := old.state(); s != "term" || r.drain.Counts()["terminated/"+AgeExpired] != 1 {
		t.Fatalf("a signal older than a 1h max_age: %s, %v", s, r.drain.Counts())
	}
}

func TestDrainFinishesTheBatchInFlightAtShutdown(t *testing.T) {
	r := newDrainRig(t)
	r.ing.block = make(chan struct{})
	m := signedMsg(r.ev, 1, nil)
	r.fetch.push(m)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.drain.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(r.ev.list(), "begin") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	close(r.ing.block)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after shutdown")
	}
	if s, _ := m.state(); s != "ack" {
		t.Fatalf("the batch in flight at shutdown: %s, want ack after its commit", s)
	}
}

func TestDrainStopsWhenTheConsumerIsGone(t *testing.T) {
	r := newDrainRig(t)
	r.fetch.err = jetstream.ErrConsumerDeleted
	done := make(chan struct{})
	go func() { defer close(done); r.drain.Run(context.Background()) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept going with its consumer gone")
	}
}

func TestDrainIdleTickFlushesTheRefusalLog(t *testing.T) {
	r := newDrainRig(t)
	r.verify.interval = time.Hour
	m := signedMsg(r.ev, 1, nil)
	m.header.Del(HeaderSignature)
	m2 := signedMsg(r.ev, 2, nil)
	m2.header.Del(HeaderSignature)
	r.drain.process(context.Background(), []DrainMessage{m, m2})
	before := strings.Count(r.logText(), "refused before decode")
	r.verify.now = func() time.Time { return drainNow.Add(2 * time.Hour) }
	// Wait for the line itself: a stop right after the fetch was counted
	// can end the run before its idle tick.
	r.runUntil(t, func() bool { return strings.Count(r.logText(), "refused before decode") > before })
	if after := strings.Count(r.logText(), "refused before decode"); after != before+1 {
		t.Fatalf("refusal log lines %d -> %d; the idle tick must write the pending counts", before, after)
	}
}

func drainQuietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)) }

// A row the database refuses for its data fails the batch's transaction;
// the drain then ingests each signal on its own, terminates the refused one
// and stores the others, instead of redelivering the whole batch forever.
func TestDrainIsolatesARowTheDatabaseRefuses(t *testing.T) {
	r := newDrainRig(t)
	good1, bad, good2 := signedMsg(r.ev, 1, nil), signedMsg(r.ev, 2, nil), signedMsg(r.ev, 3, nil)
	r.ing.badRow = bad.id
	r.drain.process(context.Background(), []DrainMessage{good1, bad, good2})
	for _, m := range []*fakeMsg{good1, good2} {
		if s, _ := m.state(); s != "ack" {
			t.Errorf("%s: %s, want ack", m.id, s)
		}
	}
	if s, _ := bad.state(); s != "term" {
		t.Fatalf("the refused row: %s, want term", s)
	}
	r.ing.storedOnce(t, good1.id, good2.id)
	if c := r.drain.Counts(); c["terminated/"+DrainReasonStorageRefused] != 1 || c["ingested/"] != 2 || c["nak/"+DrainReasonTransient] != 0 {
		t.Fatalf("counts %v", c)
	}
	// A failure that is not the data's (a lost connection) is still nak'd.
	r2 := newDrainRig(t)
	r2.ing.failNext = 1
	a, b := signedMsg(r2.ev, 4, nil), signedMsg(r2.ev, 5, nil)
	r2.drain.process(context.Background(), []DrainMessage{a, b})
	for _, m := range []*fakeMsg{a, b} {
		if s, _ := m.state(); s != "nak" {
			t.Errorf("%s after a transient failure: %s, want nak", m.id, s)
		}
	}
}

// Messages delivered with a fetch error are settled before the error is
// acted on, not left to the ack wait.
func TestDrainSettlesMessagesDeliveredWithAFetchError(t *testing.T) {
	r := newDrainRig(t)
	m := signedMsg(r.ev, 1, nil)
	r.fetch.partial, r.fetch.errPartial = []DrainMessage{m}, jetstream.ErrConsumerDeleted
	done := make(chan struct{})
	go func() { defer close(done); r.drain.Run(context.Background()) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run kept going with its consumer gone")
	}
	if s, _ := m.state(); s != "ack" {
		t.Fatalf("the message delivered with the error: %q, want ack", s)
	}
	if r.drain.progressed() {
		t.Fatal("a drain whose only fetch failed reports progress")
	}
}

// A unique violation is a conflict with a concurrent writer, which a
// redelivery resolves: it is not a refusal of the data.
func TestAUniqueViolationIsNotAStorageRefusal(t *testing.T) {
	cases := map[string]bool{"23505": false, "23502": true, "23514": true, "23503": true, "22001": true, "40001": false, "08006": false}
	for code, want := range cases {
		if got := storageRefused(&pgconn.PgError{Code: code}); got != want {
			t.Errorf("storageRefused(%s) = %v, want %v", code, got, want)
		}
	}
}

// Only a RejectError terminates a message; any other per-item error is
// redelivered.
func TestOnlyARejectErrorTerminatesAnItem(t *testing.T) {
	d := &Drain{logger: slog.New(slog.DiscardHandler), counts: map[string]uint64{}}
	ev := &events{}
	transient, rejected := &fakeMsg{id: "a", ev: ev}, &fakeMsg{id: "b", ev: ev}
	d.settleResults(
		[]drainItem{{msg: transient}, {msg: rejected}},
		[]BatchResult{{Err: errors.New("savepoint failed")}, {Err: &RejectError{Reason: "type"}}},
	)
	if c := d.Counts(); c["nak/"+DrainReasonTransient] != 1 || c["terminated/"+DrainReasonRejectedPrefix+"type"] != 1 {
		t.Fatalf("counts = %v", c)
	}
}
