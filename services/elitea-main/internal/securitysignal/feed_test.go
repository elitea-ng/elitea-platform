package securitysignal

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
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
	if _, _, expired := h.feed.Stats(); expired != 1 {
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
	if _, dropped, _ := h.feed.Stats(); dropped != 1 {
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
	project := feedFrameOf(prepared{in: Input{Type: "access.authz_denied"}, projectID: 7, severity: SeverityHigh},
		Row{EventID: "11111111-1111-4111-8111-111111111111"})
	if project.ProjectID == nil || *project.ProjectID != 7 || project.Type != "access.authz_denied" || project.Severity != "high" {
		t.Fatalf("project frame = %+v", project)
	}
	platform := feedFrameOf(prepared{in: Input{Type: "platform.chain_broken"}, projectID: 0, severity: SeverityCritical},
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
