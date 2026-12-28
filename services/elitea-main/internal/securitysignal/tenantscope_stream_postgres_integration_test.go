package securitysignal_test

// The tenant-scope property over the security signal live feed (ADR-0058
// E5.12, issue 2414). GET /console/security_signals/stream sends only signals
// newer than the connection, so its entry in tenantScopeSurfaces names
// tsLiveFeedProbe: tsStreamProbeWriting opens the stream as each principal,
// and once it is open one new signal in project A, one in project B and one
// in the platform partition are ingested through an Ingester whose Feed
// publishes on the router's bus once each row commits. Each frame is a call
// of its own, so the gate, the byte search and the project_id check apply.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// tsLiveFeedWindow is how long the probe holds each stream open: the
// signals are written at its start, so it bounds their delivery too.
const tsLiveFeedWindow = 3 * time.Second

// tsFeedBus is the in-memory live-update bus of the tenant-scope router: one
// subject, every Raw subscription gets what publish sends (core NATS in
// production).
type tsFeedBus struct {
	mu   sync.Mutex
	subs map[chan natsbus.Event]struct{}
}

// tsStreamBus is the bus tenantScopeRouter mounts the stream over.
var tsStreamBus = &tsFeedBus{subs: map[chan natsbus.Event]struct{}{}}

func (b *tsFeedBus) Raw(ctx context.Context, _ string) (<-chan natsbus.Event, func(), error) {
	ch := make(chan natsbus.Event, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			delete(b.subs, ch)
			close(ch)
		})
	}
	go func() {
		<-ctx.Done()
		stop()
	}()
	return ch, stop, nil
}

func (b *tsFeedBus) publish(_ context.Context, frame securitysignal.FeedFrame) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	evt := natsbus.Event{Type: securitysignal.FeedEventType, Source: "elitea-main", Payload: payload, Timestamp: time.Now()}
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- evt:
		default:
		}
	}
	return nil
}

// tsLiveFeedProbe is the live feed's probe: tsStreamProbeWriting, writing
// tsStreamSignals once each stream is open. The feed's gate admits a central
// viewer (the admin surface) and a project viewer (as on its own project's
// surface), so a project viewer's calls are checked against the project
// surface. On top of the generic checks it holds each frame to a partition
// the principal sees (a platform frame names no project_id, so the
// project_id check alone would miss it) and requires every new signal the
// principal sees.
func tsLiveFeedProbe(t *testing.T, f *tsFixture, router http.Handler, s *tsSurface, p tsPrincipal) []tsCall {
	t.Helper()
	gate := s
	if !p.central {
		gate = &tsSurface{route: s.route}
	}
	var written map[string]int64
	calls := tsStreamProbeWriting(tsLiveFeedWindow, func(t *testing.T, f *tsFixture) {
		written = tsStreamSignals(t, f)
	})(t, f, router, gate, p)
	got := map[string]bool{}
	for i := range calls {
		if !p.central {
			calls[i].pathProject = p.project
		}
		if calls[i].status != http.StatusOK {
			continue
		}
		var frame securitysignal.FeedFrame
		if err := json.Unmarshal(calls[i].body, &frame); err != nil {
			t.Errorf("seed %d: %s got a frame that is not one: %s", f.seed, p.name, calls[i].body)
			continue
		}
		partition, ours := written[frame.SignalID]
		if !ours {
			continue
		}
		if !p.sees(partition) {
			t.Errorf("seed %d: %s got the frame of signal %s, of partition %d it does not see", f.seed, p.name, frame.SignalID, partition)
		}
		got[frame.SignalID] = true
	}
	for id, partition := range written {
		if p.sees(partition) && !got[id] {
			t.Errorf("seed %d: %s got no frame of signal %s (partition %d) within %s", f.seed, p.name, id, partition, tsLiveFeedWindow)
		}
	}
	return calls
}

// tsStreamSignals ingests one new signal in A, one in B and one in the
// platform partition, each in its own committed transaction, through an
// Ingester whose Feed publishes on tsStreamBus; it returns the event ids
// with their partitions once the frames are published. Each is a ledger row
// of its own, so each partition has a frame to deliver.
func tsStreamSignals(t *testing.T, f *tsFixture) map[string]int64 {
	t.Helper()
	ctx := context.Background()
	feed, err := securitysignal.NewFeed(securitysignal.FeedConfig{
		Committed: securitysignal.CommittedSignals(f.pool),
		Publish:   tsStreamBus.publish,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: securitysignal.KeysForTest(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ing.SetFeed(feed)
	r := rand.New(rand.NewPCG(f.seed, uint64(time.Now().UnixNano())))
	out := map[string]int64{}
	for _, in := range []tsInput{
		tsBuild(0, tsProjectA, f.people[0], r),
		tsBuild(0, tsProjectB, f.people[2], r),
		tsBuild(6, 0, f.people[6], r),
	} {
		in.in.Time = time.Now().UTC()
		tsOwnWindow(&in.in)
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			_, err := ing.Ingest(ctx, tx, in.in)
			return err
		}); err != nil {
			t.Fatalf("seed %d: ingest a stream signal (%s in %s): %v", f.seed, in.in.Type, strconv.FormatInt(numberOfTestProject(in.in.ProjectID), 10), err)
		}
		out[in.in.EventID] = in.partition
	}
	ids := make([]string, 0, len(out))
	for id := range out {
		ids = append(ids, id)
	}
	held, err := securitysignal.CommittedSignals(f.pool)(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for id, partition := range out {
		if !held[id] {
			t.Fatalf("seed %d: the stream signal %s of partition %d has no ledger row of its own", f.seed, id, partition)
		}
	}
	feed.Round(ctx)
	if published := feed.Stats().Published; published != int64(len(out)) {
		t.Fatalf("seed %d: the feed published %d frames for the %d new ledger rows", f.seed, published, len(out))
	}
	return out
}

// tsStreamProbes numbers the stream signals of the test binary.
var tsStreamProbes atomic.Int64

// tsOwnWindow gives the signal a coalescing key no other signal has, so it is
// a ledger row of its own. Without it the signal folds into a window the
// fixture or an earlier principal's probe left open: a folded input has no row
// and, by design, no frame, and a sound stream then has nothing to send. The
// key holds the target agent; a sign-in whose target is the person can name no
// agent, but has no subject either, so its key holds the client address.
func tsOwnWindow(in *securitysignal.Input) {
	n := tsStreamProbes.Add(1)
	if in.AccountIsTarget {
		in.ClientKey = fmt.Sprintf("10.0.%d.%d", n/256%256, n%256)
		return
	}
	in.Target = &securitysignal.Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(uint64(1_000_000_000 + n)).String()}
}
