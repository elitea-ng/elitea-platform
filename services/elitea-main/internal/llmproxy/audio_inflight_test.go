package llmproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/llmproxytest"
)

// waitForArrivals waits until the backend has seen want requests.
func waitForArrivals(t *testing.T, arrived *atomic.Int64, want int64, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for arrived.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("%s: the backend saw %d requests, want %d", what, arrived.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestAudio_InFlightCapRefusesTheExtraRequestBeforeForwarding pins the
// per-principal cap. The gateway parses a whole transcription upload before
// its budget and rate checks run, so the edge must stop the N+1th parallel
// upload of one member before any byte of it is forwarded.
func TestAudio_InFlightCapRefusesTheExtraRequestBeforeForwarding(t *testing.T) {
	var arrived atomic.Int64
	// One release channel per member. With a single shared channel, the send
	// that should free one of member 11's slots could wake member 12's request
	// instead; member 11 then still held every slot, its next upload was
	// refused, and the last wait timed out ("saw 5 requests, want 6").
	unblock := make(chan struct{})
	unblockOther := make(chan struct{})
	var sawOther atomic.Bool
	backend := llmproxytest.Start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The user id is recorded before the arrival is counted: the test
		// reads sawOther as soon as it sees the count.
		other := r.Header.Get(HeaderUserID) == "12"
		if other {
			sawOther.Store(true)
		}
		arrived.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if other {
			<-unblockOther
		} else {
			<-unblock
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	defer backend.Close()
	defer close(unblock)
	defer close(unblockOther)

	p := proxyTo(t, backend, "sekret")
	member := func(userID string) *http.Request {
		req := audioRequest("/llm/v1/audio/transcriptions", strings.NewReader("audio"))
		return req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: userID, UserID: userID}))
	}
	serve := func(req *http.Request, codes chan<- int) {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		codes <- rec.Code
	}

	done := make(chan int, maxAudioInFlightPerPrincipal+2)
	for range maxAudioInFlightPerPrincipal {
		go serve(member("11"), done)
	}
	waitForArrivals(t, &arrived, maxAudioInFlightPerPrincipal, "the capped uploads")

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, member("11"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429; body=%s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec.Body.Bytes()); got != "too_many_concurrent_requests" {
		t.Fatalf("code = %q, want too_many_concurrent_requests", got)
	}
	if got := arrived.Load(); got != maxAudioInFlightPerPrincipal {
		t.Fatalf("the backend saw %d requests, want %d: the refused upload was forwarded", got, maxAudioInFlightPerPrincipal)
	}

	// Another member is not affected by the first member's uploads.
	go serve(member("12"), done)
	waitForArrivals(t, &arrived, maxAudioInFlightPerPrincipal+1, "another member's upload")
	if !sawOther.Load() {
		t.Fatal("member 12's upload reached the backend without its user id; the release below would race")
	}

	// A finished request frees its slot.
	unblock <- struct{}{}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("a finished request answered %d, want 200", code)
	}
	go serve(member("11"), done)
	waitForArrivals(t, &arrived, maxAudioInFlightPerPrincipal+2, "the upload after a slot was released")
}

// TestAudio_InFlightCapLeavesOtherRoutesAlone: the cap counts audio requests
// only. A chat stream of the same member never takes or needs a slot.
func TestAudio_InFlightCapLeavesOtherRoutesAlone(t *testing.T) {
	inFlight := newAudioInFlight(1)
	if !inFlight.acquire("user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000001") {
		t.Fatal("the first slot was refused")
	}
	req := audioRequest("/llm/v1/chat/completions", strings.NewReader("{}"))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001"}))
	rec := httptest.NewRecorder()
	if _, release, ok := limitAudioRequest(rec, req, inFlight); !ok {
		t.Fatalf("a chat request was refused by the audio cap; status=%d", rec.Code)
	} else {
		release()
	}
	inFlight.release("user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000001")
	if len(inFlight.count) != 0 {
		t.Fatalf("released slots are kept: %v", inFlight.count)
	}
}
