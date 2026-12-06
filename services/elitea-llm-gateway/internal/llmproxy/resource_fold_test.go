package llmproxy

// ADR-0058 E1.20b (#2653): a delivered rate-limit refusal folds into its
// bucket of the second. Through the real handler and request log: 100
// refusals of one user give ONE signal of count 100; every refused row
// carries the bucket's event id (so reconcile rebuilds a lost message as one
// signal of count 100) and every refusal's notice reference (the value the
// refusal text shows, requestlog key "resource:<event id>") is the bucket's,
// the one the published signal carries and Main stores. Another user's
// refusals never share the bucket.

import (
	"context"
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
	mu   sync.Mutex
	refs map[string][]signalpub.NoticeReference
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
	return resp.Code
}

func TestRefusalsOfOneBucketPublishOneSignalAndShareItsIDAndReference(t *testing.T) {
	capture := &signalCapture{}
	// The fold clock never moves: every refusal is in one second, flushed
	// by Stop.
	pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: func() signalpub.Transport { return capture }, Clock: roundClock})
	srv := newLoggedServer(failureHandler(t, pub))
	shown := &shownReferences{refs: map[string][]signalpub.NoticeReference{}}
	if code := shown.serve(srv, failureRequest(t, "warmup")); code != http.StatusOK {
		t.Fatalf("warm-up status %d", code)
	}
	clear(shown.refs) // the admitted warm-up shows no reference
	const n = 100
	for range n {
		if code := shown.serve(srv, memberChatRequest(t, limitedProject, "7")); code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", code)
		}
	}
	for range 3 {
		if code := shown.serve(srv, memberChatRequest(t, limitedProject, "9")); code != http.StatusTooManyRequests {
			t.Fatalf("status %d, want 429", code)
		}
	}
	rows := srv.rows(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub.Stop(ctx)

	byUser := map[int64]signalpub.Signal{}
	for _, s := range capture.signals(t) {
		if s.Type != signalRateLimited {
			continue
		}
		if _, dup := byUser[s.UserID]; dup {
			t.Fatalf("user %d has two signals for one second", s.UserID)
		}
		byUser[s.UserID] = s
	}
	seven, nine := byUser[7], byUser[9]
	if len(byUser) != 2 || seven.Count != n || nine.Count != 3 {
		t.Fatalf("signals %+v, want one of count %d for user 7 and one of count 3 for user 9", byUser, n)
	}
	if seven.EventID == nine.EventID || seven.NoticeReference == nine.NoticeReference || seven.NoticeReference == "" {
		t.Fatal("two users' refusals share a bucket's event id or reference")
	}
	// Every refusal shows its bucket's reference.
	for user, want := range map[string]signalpub.NoticeReference{"7": seven.NoticeReference, "9": nine.NoticeReference} {
		refs := shown.refs[user]
		for i, ref := range refs {
			if ref != want {
				t.Fatalf("user %s refusal %d shows reference %q, want the bucket's %q", user, i, ref, want)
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
