package security

// The live feed across replicas (ADR-0058 E5.12, issue 2414): two replicas,
// each with its own NATS connection and its own Stream, on one NATS server.
// A signal committed through replica 1 (its securitysignal.Feed, which
// publishes once the row is visible; the commit check itself is
// TestFeedPublishesAnIngestedSignalAfterCommitOnly) appears on a stream
// opened on replica 2, without a reload. Runs against ELITEA_TEST_NATS_URL,
// which ci-go.yml provides.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

const natsTestURLEnv = "ELITEA_TEST_NATS_URL"

// replica is one Main replica's half of the feed: its bus, its Stream and
// its Feed.
type replica struct {
	bus    *natsbus.EventBus
	stream *Stream
	feed   *securitysignal.Feed
	server *httptest.Server
}

func newReplica(t *testing.T, url string, projects ...int64) *replica {
	t.Helper()
	conn, err := nats.Connect(url, nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect %s: %v", url, err)
	}
	t.Cleanup(conn.Close)
	bus := natsbus.NewFromConn(conn, "elitea-main")
	feed, err := securitysignal.NewFeed(securitysignal.FeedConfig{
		// Every offered row is committed: the commit check has its own test.
		Committed: func(_ context.Context, ids []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, id := range ids {
				out[id] = true
			}
			return out, nil
		},
		Publish: func(ctx context.Context, frame securitysignal.FeedFrame) error {
			return bus.Publish(ctx, events.SecuritySignalsChannel, securitysignal.FeedEventType, frame)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &replica{bus: bus, feed: feed, stream: streamWith(bus, false, true, projects...)}
	r.server = httptest.NewServer(http.HandlerFunc(r.stream.Serve))
	t.Cleanup(r.server.Close)
	return r
}

func TestSignalCommittedOnOneReplicaReachesAStreamOnAnother(t *testing.T) {
	url := os.Getenv(natsTestURLEnv)
	if url == "" {
		t.Skip("set " + natsTestURLEnv + " to run the live feed replica test")
	}
	one := newReplica(t, url, projectA)
	two := newReplica(t, url, projectA)
	viewer := openStream(t, two.server.URL)
	// The subscription is made before the viewer reads "connected"; a flush
	// on replica 2's connection makes sure the server has it.
	if err := two.bus.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}

	const (
		idA = "44444444-4444-4444-8444-444444444444"
		idB = "55555555-5555-4555-8555-555555555555"
	)
	// A frame of B first: replica 2 drops it for a viewer of A only.
	one.feed.Offer(projectFrame(idB, ptr(projectB)), projectFrame(idA, ptr(projectA)))
	one.feed.Round(context.Background())
	if published := one.feed.Stats().Published; published != 2 {
		t.Fatalf("replica 1 published %d frames, want 2", published)
	}
	viewer.expect(t, idA)
}
