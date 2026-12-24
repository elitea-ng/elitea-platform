package securitysignal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// feedHarness is a Feed over a commit check the test controls and a
// publisher that records.
type feedHarness struct {
	mu        sync.Mutex
	visible   map[string]bool
	published []FeedFrame
	now       time.Time
	feed      *Feed
}

func newFeedHarness(t *testing.T, capacity int) *feedHarness {
	t.Helper()
	h := &feedHarness{visible: map[string]bool{}, now: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)}
	feed, err := NewFeed(FeedConfig{
		Committed: func(_ context.Context, ids []string) (map[string]bool, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			out := map[string]bool{}
			for _, id := range ids {
				if h.visible[id] {
					out[id] = true
				}
			}
			return out, nil
		},
		Publish: func(_ context.Context, frame FeedFrame) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.published = append(h.published, frame)
			return nil
		},
		Capacity: capacity,
		Now: func() time.Time {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.now
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.feed = feed
	return h
}

func (h *feedHarness) commit(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.visible[id] = true
}

func (h *feedHarness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

func (h *feedHarness) publishedIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.published))
	for _, f := range h.published {
		out = append(out, f.SignalID)
	}
	return out
}

func TestFeedPublishesAFrameOnlyAfterItsRowCommits(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.feed.Offer(FeedFrame{SignalID: "a", Type: "access.authz_denied", Severity: "medium"})
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 0 {
		t.Fatalf("published %v before the commit", got)
	}
	h.commit("a")
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("published %v after the commit, want [a]", got)
	}
	// Published once: a later round publishes nothing again.
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 1 {
		t.Fatalf("published %v, want one frame", got)
	}
}

func TestFeedDropsAFrameWhoseRowNeverCommits(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.feed.Offer(FeedFrame{SignalID: "rolled-back"}, FeedFrame{SignalID: "late"})
	h.advance(DefaultFeedDeadline)
	h.commit("late")
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 1 || got[0] != "late" {
		t.Fatalf("published %v, want [late]", got)
	}
	if expired := h.feed.Stats().Expired; expired != 1 {
		t.Fatalf("expired = %d, want 1", expired)
	}
	// The rolled-back row is gone from the queue: committing its id later
	// publishes nothing.
	h.commit("rolled-back")
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 1 {
		t.Fatalf("published %v after the deadline, want only [late]", got)
	}
}

func TestFeedOfferNeverBlocksAndCountsWhatDoesNotFit(t *testing.T) {
	h := newFeedHarness(t, 2)
	h.feed.Offer(FeedFrame{SignalID: "1"}, FeedFrame{SignalID: "2"}, FeedFrame{SignalID: "3"})
	if dropped := h.feed.Stats().Dropped; dropped != 1 {
		t.Fatalf("dropped = %d, want 1", dropped)
	}
	h.commit("1")
	h.commit("2")
	h.commit("3")
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 2 {
		t.Fatalf("published %v, want the two queued frames", got)
	}
}

func TestFeedKeepsFramesWhenTheCommitCheckFails(t *testing.T) {
	published := 0
	fail := true
	feed, err := NewFeed(FeedConfig{
		Committed: func(context.Context, []string) (map[string]bool, error) {
			if fail {
				return nil, errors.New("database down")
			}
			return map[string]bool{"a": true}, nil
		},
		Publish: func(context.Context, FeedFrame) error { published++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	feed.Offer(FeedFrame{SignalID: "a"})
	feed.Round(context.Background())
	if published != 0 {
		t.Fatal("published without a commit check")
	}
	fail = false
	feed.Round(context.Background())
	if published != 1 {
		t.Fatalf("published %d after the check recovered, want 1", published)
	}
}

func TestNewFeedRefusesAnIncompleteConfig(t *testing.T) {
	if _, err := NewFeed(FeedConfig{Publish: func(context.Context, FeedFrame) error { return nil }}); !errors.Is(err, ErrFeedIncomplete) {
		t.Fatalf("no commit check: %v", err)
	}
}

// The frame of a row: ids and enums only; the platform partition has no
// project.
func TestFeedFrameOfCarriesIDsAndEnumsOnly(t *testing.T) {
	project := feedFrameOf(prepared{in: Input{Type: "access.authz_denied"}, projectID: objectids.ProjectIDFromTestNumber(uint64(7)), severity: SeverityHigh},
		Row{EventID: "11111111-1111-4111-8111-111111111111"})
	if project.ProjectID == nil || *project.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) || project.Type != "access.authz_denied" || project.Severity != "high" {
		t.Fatalf("project frame = %+v", project)
	}
	platform := feedFrameOf(prepared{in: Input{Type: "platform.chain_broken"}, projectID: objectids.ProjectIDFromTestNumber(uint64(0)), severity: SeverityCritical},
		Row{EventID: "22222222-2222-4222-8222-222222222222"})
	if platform.ProjectID != nil {
		t.Fatalf("platform frame names project %d", *platform.ProjectID)
	}
	for _, tc := range []struct {
		name string
		out  Outcome
		want bool
	}{
		{"new", Outcome{}, true},
		{"duplicate", Outcome{Duplicate: true}, false},
		{"coalesced", Outcome{Coalesced: true}, false},
		{"capped", Outcome{Capped: RowCapKey}, false},
	} {
		if got := newRow(Row{EventID: "x"}, tc.out); got != tc.want {
			t.Errorf("%s: newRow = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A frame offered again while its signal waits is queued once (review of
// PR 3759).
func TestFeedQueuesASignalOnce(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.feed.Offer(FeedFrame{SignalID: "a"}, FeedFrame{SignalID: "a"})
	h.feed.Offer(FeedFrame{SignalID: "a"})
	h.commit("a")
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 1 {
		t.Fatalf("published %v, want one frame", got)
	}
	// Once published it may be offered again (a new write of the id is
	// not this package's case, but the queue must not remember it).
	h.feed.Offer(FeedFrame{SignalID: "a"})
	h.feed.Round(context.Background())
	if got := h.publishedIDs(); len(got) != 2 {
		t.Fatalf("published %v after a second offer, want two", got)
	}
}

// The frames of a long-open transaction at the front of the queue do not
// hold back the frames behind them: a round's waiting frames go to the back
// (review of PR 3759).
func TestFeedWaitingFramesDoNotHoldBackTheRest(t *testing.T) {
	h := newFeedHarness(t, 0)
	for i := range feedBatch {
		h.feed.Offer(FeedFrame{SignalID: fmt.Sprintf("open-%d", i)})
	}
	h.feed.Offer(FeedFrame{SignalID: "behind"})
	h.commit("behind")
	h.feed.Round(context.Background()) // reads the open ones; they wait
	h.feed.Round(context.Background()) // reads "behind" first
	if got := h.publishedIDs(); len(got) != 1 || got[0] != "behind" {
		t.Fatalf("published %v, want [behind]", got)
	}
	h.feed.mu.Lock()
	waiting, queued := len(h.feed.pending), len(h.feed.queued)
	h.feed.mu.Unlock()
	if waiting != feedBatch || queued != feedBatch {
		t.Fatalf("waiting %d queued %d, want %d", waiting, queued, feedBatch)
	}
}

// A failing bus or commit check warns at most once a minute and is
// counted (review of PR 3759).
func TestFeedWarnsOncePerMinuteAndCountsRefusedFrames(t *testing.T) {
	var logs bytes.Buffer
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	feed, err := NewFeed(FeedConfig{
		Committed: func(_ context.Context, ids []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, id := range ids {
				out[id] = true
			}
			return out, nil
		},
		Publish: func(context.Context, FeedFrame) error { return errors.New("bus down") },
		Logger:  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	feed.Offer(FeedFrame{SignalID: "a"}, FeedFrame{SignalID: "b"})
	feed.Round(context.Background())
	if n := strings.Count(logs.String(), "publish failed"); n != 1 {
		t.Fatalf("%d warnings for two refused frames, want 1:\n%s", n, logs.String())
	}
	now = now.Add(feedWarnEvery)
	feed.Offer(FeedFrame{SignalID: "c"})
	feed.Round(context.Background())
	if n := strings.Count(logs.String(), "publish failed"); n != 2 {
		t.Fatalf("%d warnings a minute later, want 2", n)
	}
	if got := feed.Stats(); got.PublishFailed != 3 || got.Published != 0 {
		t.Fatalf("stats = %+v, want 3 refused", got)
	}
}

// The feed's outcomes are exported, at zero before a feed is installed.
func TestSignalMetricsExportTheFeedOutcomes(t *testing.T) {
	m := NewSignalMetrics(nil)
	series := scrapeSeries(t, writeText(t, m))[MetricFeedFrames]
	for _, o := range FeedOutcomes {
		if v, ok := series[`outcome="`+o+`"`]; !ok || v != 0 {
			t.Fatalf("outcome %s = %v (present %v), want 0", o, v, ok)
		}
	}
	m.SetFeedStats(func() FeedStats { return FeedStats{Published: 5, Expired: 2} })
	series = scrapeSeries(t, writeText(t, m))[MetricFeedFrames]
	if series[`outcome="published"`] != 5 || series[`outcome="expired"`] != 2 {
		t.Fatalf("series = %v", series)
	}
}

// Issue 3760: a feed whose bus refuses its frames reports itself degraded
// until a publish succeeds, and forgets a failure after the window.
func TestFeedHealthTracksPublishFailures(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	health := &FeedHealth{}
	failing := true
	feed, err := NewFeed(FeedConfig{
		Committed: func(_ context.Context, ids []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, id := range ids {
				out[id] = true
			}
			return out, nil
		},
		Publish: func(context.Context, FeedFrame) error {
			if failing {
				return errors.New("permissions violation")
			}
			return nil
		},
		Health: health,
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if health.PublishFailing(now) {
		t.Fatal("a feed that published nothing is degraded")
	}
	feed.Offer(FeedFrame{SignalID: "a"})
	feed.Round(context.Background())
	if !health.PublishFailing(now) {
		t.Fatal("a refused publish did not degrade the feed")
	}
	if health.PublishFailing(now.Add(FeedDegradedWindow)) {
		t.Fatal("a failure is remembered past the window")
	}
	failing = false
	feed.Offer(FeedFrame{SignalID: "b"})
	feed.Round(context.Background())
	if health.PublishFailing(now) {
		t.Fatal("a successful publish did not clear the degraded state")
	}
	var none *FeedHealth
	if none.PublishFailing(now) {
		t.Fatal("a nil health is degraded")
	}
}
