package security

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// fakeFeedSource is a bus with one subject: every Raw subscription gets
// what publish sends.
type fakeFeedSource struct {
	mu       sync.Mutex
	subs     map[int]chan natsbus.Event
	next     int
	opened   int
	channels []string
	err      error
}

func newFakeFeedSource() *fakeFeedSource { return &fakeFeedSource{subs: map[int]chan natsbus.Event{}} }

func (f *fakeFeedSource) Raw(ctx context.Context, channel string) (<-chan natsbus.Event, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, nil, f.err
	}
	f.opened++
	f.channels = append(f.channels, channel)
	id := f.next
	f.next++
	ch := make(chan natsbus.Event, 16)
	f.subs[id] = ch
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			if c, ok := f.subs[id]; ok {
				delete(f.subs, id)
				close(c)
			}
		})
	}
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return ch, cancel, nil
}

func (f *fakeFeedSource) publish(evt natsbus.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ch := range f.subs {
		ch <- evt
	}
}

func (f *fakeFeedSource) live() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs)
}

func callerHolds(v bool) HoldsForCaller { return func(*http.Request) (bool, error) { return v, nil } }

func streamWith(source FeedSource, central, member bool, projects ...int64) *Stream {
	return NewStream(StreamConfig{
		Source: source, Central: callerHolds(central), Member: callerHolds(member),
		InProject: func(_ *http.Request, projectID string) (bool, error) {
			for _, p := range projects {
				if projectID == objectids.ProjectIDFromTestNumber(uint64(p)).String() {
					return true, nil
				}
			}
			return false, nil
		},
	})
}

func TestStreamRefusesBeforeStreaming(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream *Stream
		want   int
	}{
		{"no bus", streamWith(nil, true, true), http.StatusServiceUnavailable},
		{"no bus, no permission", streamWith(nil, false, false), http.StatusForbidden},
		{"no permission", streamWith(newFakeFeedSource(), false, false), http.StatusForbidden},
		{"nil stream", nil, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.stream.Serve(rec, httptest.NewRequest(http.MethodGet, "/api/v2/console"+StreamPath, nil))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if ct := rec.Header().Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
				t.Fatal("a refusal started a stream")
			}
		})
	}
	failing := newFakeFeedSource()
	failing.err = errors.New("nats down")
	rec := httptest.NewRecorder()
	streamWith(failing, true, true).Serve(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("subscribe failure: status = %d, want 503", rec.Code)
	}
	errCentral := NewStream(StreamConfig{
		Source: newFakeFeedSource(), Central: func(*http.Request) (bool, error) { return false, errors.New("db") },
		Member: callerHolds(true), InProject: func(*http.Request, string) (bool, error) { return true, nil },
	})
	rec = httptest.NewRecorder()
	errCentral.Serve(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("scope failure: status = %d, want 500", rec.Code)
	}
}

// sseClient opens the stream and collects the data lines of its frames.
type sseClient struct {
	frames chan string
	cancel context.CancelFunc
	done   chan struct{}
}

func openStream(t *testing.T, url string) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("status = %d", resp.StatusCode)
	}
	c := &sseClient{frames: make(chan string, 16), cancel: cancel, done: make(chan struct{})}
	connected := make(chan struct{})
	go func() {
		defer close(c.done)
		defer func() { _ = resp.Body.Close() }()
		scanner := bufio.NewScanner(resp.Body)
		var event string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == ":connected" || line == ": connected":
				close(connected)
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:") && event == StreamEventType:
				c.frames <- strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
	}()
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("the stream never said connected")
	}
	t.Cleanup(c.close)
	return c
}

func (c *sseClient) close() {
	c.cancel()
	<-c.done
}

// expect reads the next frame relayed to the client: it must name want.
// Frames arrive in publish order, so a dropped frame is never read here.
func (c *sseClient) expect(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-c.frames:
		if !strings.Contains(got, want) {
			t.Fatalf("frame %s, want one naming %s", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no frame naming %s", want)
	}
}

func TestStreamSharesOneSubscriptionAndScopesEachViewer(t *testing.T) {
	source := newFakeFeedSource()
	stream := streamWith(source, false, true, projectA)
	centralStream := NewStream(StreamConfig{Source: source, Central: callerHolds(true), Member: callerHolds(false),
		InProject: func(*http.Request, string) (bool, error) { return false, nil }})
	// Both routes on one replica share one Stream in production; here the
	// project-only viewer and the central viewer are two Streams over one
	// source so each has its own scope answers.
	// Cleanups, not defers: a server's Close waits for its open streams, so
	// the clients (cleaned up after, so closed first) must end them.
	projectSrv := httptest.NewServer(http.HandlerFunc(stream.Serve))
	t.Cleanup(projectSrv.Close)
	centralSrv := httptest.NewServer(http.HandlerFunc(centralStream.Serve))
	t.Cleanup(centralSrv.Close)

	first := openStream(t, projectSrv.URL)
	second := openStream(t, projectSrv.URL)
	central := openStream(t, centralSrv.URL)
	if got := source.channels; len(got) != 2 || got[0] != events.SecuritySignalsChannel {
		t.Fatalf("subscriptions %v: want one per Stream on %s", got, events.SecuritySignalsChannel)
	}

	const (
		idA = "11111111-1111-4111-8111-111111111111"
		idB = "22222222-2222-4222-8222-222222222222"
	)
	source.publish(frameEvent(t, StreamEventType, projectFrame(idB, ptr(projectB))))
	source.publish(frameEvent(t, "budget.soft_alert", projectFrame(idA, ptr(projectA))))
	source.publish(frameEvent(t, StreamEventType, projectFrame(idA, ptr(projectA))))
	// The project viewers get A only (B and the wrong type are dropped);
	// the central viewer gets B then A.
	first.expect(t, idA)
	second.expect(t, idA)
	central.expect(t, idB)
	central.expect(t, idA)

	// The last viewer of a Stream leaving ends its subscription.
	first.close()
	second.close()
	deadline := time.Now().Add(10 * time.Second)
	for source.live() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("%d subscriptions live after the project viewers left, want 1", source.live())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// liveSource is a feed source that also says whether its connection is up.
type liveSource struct {
	*fakeFeedSource
	up func() bool
}

func (l liveSource) Live() bool { return l.up() }

// sseEvents reads every event name of a stream, with its data, until closed.
func openEvents(t *testing.T, url string) <-chan [2]string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = resp.Body.Close() })
	out := make(chan [2]string, 32)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		var event string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				out <- [2]string{event, strings.TrimSpace(strings.TrimPrefix(line, "data:"))}
			case strings.HasPrefix(line, ": heartbeat"), strings.HasPrefix(line, ":heartbeat"):
				out <- [2]string{"comment", "heartbeat"}
			}
		}
	}()
	return out
}

func nextEvent(t *testing.T, events <-chan [2]string) [2]string {
	t.Helper()
	select {
	case e := <-events:
		return e
	case <-time.After(10 * time.Second):
		t.Fatal("no event")
		return [2]string{}
	}
}

// Issue 3760: a feed that cannot publish tells its viewer, on open and on
// every heartbeat, and goes back to plain heartbeats once it publishes.
func TestStreamSendsDegradedWhileThePublishFails(t *testing.T) {
	health := &securitysignal.FeedHealth{}
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	feed, err := securitysignal.NewFeed(securitysignal.FeedConfig{
		Committed: func(_ context.Context, ids []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, id := range ids {
				out[id] = true
			}
			return out, nil
		},
		Publish: func(context.Context, securitysignal.FeedFrame) error { return errors.New("permissions violation") },
		Health:  health, Now: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	feed.Offer(securitysignal.FeedFrame{SignalID: "a"})
	feed.Round(context.Background())

	stream := NewStream(StreamConfig{
		Source: newFakeFeedSource(), Central: callerHolds(true), Member: callerHolds(false),
		InProject: func(*http.Request, string) (bool, error) { return false, nil },
		Heartbeat: 20 * time.Millisecond, Health: health, Now: clock,
	})
	srv := httptest.NewServer(http.HandlerFunc(stream.Serve))
	t.Cleanup(srv.Close)
	events := openEvents(t, srv.URL)

	want := [2]string{DegradedEventType, `{"reason":"publish_failing"}`}
	if got := nextEvent(t, events); got != want {
		t.Fatalf("first event %v, want %v on open", got, want)
	}
	if got := nextEvent(t, events); got != want {
		t.Fatalf("heartbeat event %v, want the degraded frame repeated", got)
	}
	// A later publish succeeds: the stream is back to plain heartbeats.
	mu.Lock()
	now = now.Add(time.Second)
	mu.Unlock()
	feed2, _ := securitysignal.NewFeed(securitysignal.FeedConfig{
		Committed: func(_ context.Context, ids []string) (map[string]bool, error) { return map[string]bool{"b": true}, nil },
		Publish:   func(context.Context, securitysignal.FeedFrame) error { return nil },
		Health:    health, Now: clock,
	})
	feed2.Offer(securitysignal.FeedFrame{SignalID: "b"})
	feed2.Round(context.Background())
	for range 20 {
		if e := nextEvent(t, events); e == [2]string{"comment", "heartbeat"} {
			return
		}
	}
	t.Fatal("the degraded frame never stopped after a successful publish")
}

// A viewer of a replica whose connection to the live-update server is down is
// told the same, with its own reason.
func TestStreamSendsDegradedWhileTheSubscriptionIsNotLive(t *testing.T) {
	var up atomic.Bool
	source := liveSource{newFakeFeedSource(), up.Load}
	stream := NewStream(StreamConfig{
		Source: source, Central: callerHolds(true), Member: callerHolds(false),
		InProject: func(*http.Request, string) (bool, error) { return false, nil },
		Heartbeat: 20 * time.Millisecond,
	})
	srv := httptest.NewServer(http.HandlerFunc(stream.Serve))
	t.Cleanup(srv.Close)
	events := openEvents(t, srv.URL)
	if got := nextEvent(t, events); got != [2]string{DegradedEventType, `{"reason":"subscription_down"}`} {
		t.Fatalf("event %v, want the subscription_down degraded frame", got)
	}
	up.Store(true)
	for range 20 {
		if e := nextEvent(t, events); e == [2]string{"comment", "heartbeat"} {
			return
		}
	}
	t.Fatal("the degraded frame never stopped once the connection was up")
}
