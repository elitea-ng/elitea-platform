package llmproxy

// ADR-0058 E1.20b (#2653): a delivered rate-limit refusal folds into its
// bucket of the second. Through the real handler and request log: 100
// refusals of one user give ONE signal of count 100; every refused row
// carries the bucket's event id (so reconcile rebuilds a lost message as one
// signal of count 100) and every refusal's notice reference (the value the
// refusal text shows, requestlog key "resource:<event id>") is the bucket's,
// the one the published signal carries, the refusal body's error.reference
// and the reference Main stores. Another user's
// refusals never share the bucket.

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// shownReferences serves requests and records, per user header, the notice
// reference each refusal holds for its text.
type shownReferences struct {
	mu     sync.Mutex
	refs   map[string][]signalpub.NoticeReference
	bodies map[string][]string // error.reference of each refusal body
}

func (s *shownReferences) serve(srv *loggedServer, req *http.Request) int {
	resp := httptest.NewRecorder()
	user := req.Header.Get(headerUserID)
	requestlog.Middleware(srv.rec)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.h.Chat(w, r)
		e := requestlog.FromContext(r.Context())
		ref := e.NoticeReferenceOf("resource:" + e.EventID().String())
		s.mu.Lock()
		s.refs[user] = append(s.refs[user], ref)
		s.mu.Unlock()
	})).ServeHTTP(resp, req)
	if resp.Code == http.StatusTooManyRequests {
		var body struct {
			Error struct {
				Reference string `json:"reference"`
			} `json:"error"`
		}
		_ = json.Unmarshal(resp.Body.Bytes(), &body)
		s.mu.Lock()
		s.bodies[user] = append(s.bodies[user], body.Error.Reference)
		s.mu.Unlock()
	}
	return resp.Code
}

func TestRefusalsOfOneBucketPublishOneSignalAndShareItsIDAndReference(t *testing.T) {
	capture := &signalCapture{}
	// The fold clock never moves: every refusal is in one second, flushed
	// by Stop.
	pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: func() signalpub.Transport { return capture }, Clock: roundClock})
	srv := newLoggedServer(failureHandler(t, pub))
	shown := &shownReferences{refs: map[string][]signalpub.NoticeReference{}, bodies: map[string][]string{}}
	if code := shown.serve(srv, failureRequest(t, "warmup")); code != http.StatusOK {
		t.Fatalf("warm-up status %d", code)
	}
	clear(shown.refs) // the admitted warm-up shows no reference
	const n = 100
	for range n {
		if code := shown.serve(srv, memberChatRequest(t, limitedProject, "00000000-0000-0000-0000-000000000007")); code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", code)
		}
	}
	for range 3 {
		if code := shown.serve(srv, memberChatRequest(t, limitedProject, "00000000-0000-0000-0000-000000000009")); code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", code)
		}
	}
	rows := srv.rows(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)

	byUser := map[objectids.UserID]signalpub.Signal{}
	for _, s := range capture.signals(t) {
		if s.Type != signalRateLimited {
			continue
		}
		if _, dup := byUser[s.UserID]; dup {
			t.Fatalf("user %v has two signals for one second", s.UserID)
		}
		byUser[s.UserID] = s
	}
	seven, nine := byUser[objectids.UserIDFromTestNumber(7)], byUser[objectids.UserIDFromTestNumber(9)]
	if len(byUser) != 2 || seven.Count != n || nine.Count != 3 {
		t.Fatalf("signals %+v, want one of count %d for user 7 and one of count 3 for user 9", byUser, n)
	}
	if seven.EventID == nine.EventID || seven.NoticeReference == nine.NoticeReference || seven.NoticeReference == "" {
		t.Fatal("two users' refusals share a bucket's event id or reference")
	}
	// Every refusal shows its bucket's reference: held for the request and
	// written to the refusal body as error.reference (E6.2), so the
	// reference of the hundredth refusal resolves to the bucket's.
	for user, want := range map[string]signalpub.NoticeReference{uid(7): seven.NoticeReference, uid(9): nine.NoticeReference} {
		refs, bodies := shown.refs[user], shown.bodies[user]
		if len(bodies) != len(refs) {
			t.Fatalf("user %s: %d refusal bodies for %d refusals", user, len(bodies), len(refs))
		}
		for i, ref := range refs {
			if ref != want || bodies[i] != string(want) {
				t.Fatalf("user %s refusal %d shows reference %q and body %q, want the bucket's %q", user, i, ref, bodies[i], want)
			}
		}
	}
	// Every refused row carries its bucket's event id.
	perID := map[string]int{}
	for _, r := range rows {
		if r.Status == http.StatusTooManyRequests {
			perID[r.EventID.String()]++
		}
	}
	if perID[string(seven.EventID)] != n || perID[string(nine.EventID)] != 3 || len(perID) != 2 {
		t.Fatalf("refused rows per event id %v, want %d under %s and 3 under %s", perID, n, seven.EventID, nine.EventID)
	}
}

// A refusal offered for folding twice in one request (a second pass over
// the same verdict) is counted once: before folding, Main's one row per
// event id dropped the duplicate.
func TestARefusalFoldedTwiceInOneRequestCountsOnce(t *testing.T) {
	capture := &signalCapture{}
	pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: func() signalpub.Transport { return capture }, Clock: roundClock})
	h := &Handler{signals: pub}
	v := budgetVerdict{errType: "rate_limit_error"}
	requestlog.Middleware(requestlog.New(&verdictSink{}, nil))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.publishRefusal(r.Context(), v)
		h.publishRefusal(r.Context(), v)
	})).ServeHTTP(httptest.NewRecorder(), memberChatRequest(t, limitedProject, "00000000-0000-0000-0000-000000000007"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)
	var limited []signalpub.Signal
	for _, s := range capture.signals(t) {
		if s.Type == signalRateLimited {
			limited = append(limited, s)
		}
	}
	if len(limited) != 1 || limited[0].Count > 1 {
		t.Fatalf("signals %+v, want one refusal counted once", limited)
	}
}

// Past the key cap a refusal folds into the overflow bucket: its row takes
// the overflow bucket's event id and its body shows NO reference, never
// another user's and never one that resolves to nothing.
func TestAnOverflowedRefusalShowsNoReference(t *testing.T) {
	capture := &signalCapture{}
	pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: func() signalpub.Transport { return capture }, Clock: roundClock, FoldKeys: 1})
	srv := newLoggedServer(failureHandler(t, pub))
	shown := &shownReferences{refs: map[string][]signalpub.NoticeReference{}, bodies: map[string][]string{}}
	if code := shown.serve(srv, failureRequest(t, "warmup")); code != http.StatusOK {
		t.Fatalf("warm-up status %d", code)
	}
	clear(shown.refs)
	for _, user := range []string{uid(7), uid(8), uid(9)} {
		if code := shown.serve(srv, memberChatRequest(t, limitedProject, user)); code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", code)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)
	if got := shown.bodies[uid(7)]; len(got) != 1 || got[0] == "" {
		t.Fatalf("the bucketed refusal's body references %v, want its bucket's", got)
	}
	for _, user := range []string{uid(8), uid(9)} {
		if got := shown.bodies[user]; len(got) != 1 || got[0] != "" {
			t.Fatalf("user %s's overflowed refusal body shows reference %v, want none", user, got)
		}
	}
}

// uid is the header text of test user n.
func uid(n uint64) string { return objectids.UserIDFromTestNumber(n).String() }
