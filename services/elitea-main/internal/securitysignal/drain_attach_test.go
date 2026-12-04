package securitysignal

// The drain supervisor (E1.8, #2349), in the style of the scheduler's
// budget write-back attach test: it binds with backoff, binds again after
// the consumer disappears, and drains when it reappears.

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

func TestSupervisorReattachesAfterTheConsumerDisappearsAndReappears(t *testing.T) {
	rig := newDrainRig(t)
	m := signedMsg(rig.ev, 1, nil)
	gone := &queueFetcher{err: jetstream.ErrConsumerDeleted}
	back := &queueFetcher{}
	back.push(m)

	var (
		mu       sync.Mutex
		attempts int
		sleeps   []time.Duration
	)
	build := func(f DrainFetcher) *Drain {
		d, err := NewDrain(DrainConfig{Fetch: f, DB: fakeDB{ev: rig.ev}, Ingester: rig.ing, Verifier: rig.verify,
			Now: func() time.Time { return drainNow }, Logger: drainQuietLogger()})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	sup := &DrainSupervisor{
		Logger: drainQuietLogger(),
		Bind: func(context.Context) (*Drain, error) {
			mu.Lock()
			defer mu.Unlock()
			attempts++
			switch attempts {
			case 1, 3:
				return nil, fmt.Errorf("%w: run the bootstrap", ErrSignalConsumerMissing)
			case 2:
				return build(gone), nil
			default:
				return build(back), nil
			}
		},
		Sleep: func(ctx context.Context, d time.Duration) bool {
			mu.Lock()
			sleeps = append(sleeps, d)
			mu.Unlock()
			return ctx.Err() == nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); sup.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for s, _ := m.state(); s == "" && time.Now().Before(deadline); s, _ = m.state() {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if s, _ := m.state(); s != "ack" {
		t.Fatalf("the signal after the consumer reappeared: %q, want ack", s)
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 4 {
		t.Fatalf("bind attempts = %d, want 4 (missing, bound, lost and missing, bound again)", attempts)
	}
	if len(sleeps) < 2 || sleeps[0] != time.Second {
		t.Fatalf("backoff sleeps %v, want the first at 1s", sleeps)
	}
}

func TestSupervisorReturnsWhenStopped(t *testing.T) {
	sup := &DrainSupervisor{
		Logger: drainQuietLogger(),
		Bind:   func(context.Context) (*Drain, error) { return nil, errors.New("nats down") },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); sup.Run(ctx) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor did not stop")
	}
}

func TestVerifySignalConsumer(t *testing.T) {
	good := jetstream.ConsumerConfig{FilterSubject: natsconn.SecuritySignalSubjects, AckPolicy: jetstream.AckExplicitPolicy}
	if err := verifySignalConsumer(good); err != nil {
		t.Fatalf("the bootstrap's consumer: %v", err)
	}
	for name, cfg := range map[string]jetstream.ConsumerConfig{
		"push":          {DeliverSubject: "elsewhere", FilterSubject: natsconn.SecuritySignalSubjects, AckPolicy: jetstream.AckExplicitPolicy},
		"wider filter":  {FilterSubject: "gateway.>", AckPolicy: jetstream.AckExplicitPolicy},
		"two filters":   {FilterSubjects: []string{natsconn.SecuritySignalSubjects, "x"}, AckPolicy: jetstream.AckExplicitPolicy},
		"no ack":        {FilterSubject: natsconn.SecuritySignalSubjects, AckPolicy: jetstream.AckNonePolicy},
		"no filter set": {AckPolicy: jetstream.AckExplicitPolicy},
	} {
		if err := verifySignalConsumer(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type missingBinder struct{ err error }

func (b missingBinder) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return nil, b.err
}

func TestBindNamesTheBootstrapWhenTheConsumerIsMissing(t *testing.T) {
	for _, err := range []error{jetstream.ErrConsumerNotFound, jetstream.ErrStreamNotFound} {
		_, got := BindGatewaySignalDrain(context.Background(), missingBinder{err: err}, DrainConfig{})
		if !errors.Is(got, ErrSignalConsumerMissing) {
			t.Errorf("%v: %v, want ErrSignalConsumerMissing", err, got)
		}
	}
}
