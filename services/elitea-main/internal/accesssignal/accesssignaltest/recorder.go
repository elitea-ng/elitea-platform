// Package accesssignaltest records the access refusals a handler hands to
// its signal sink, for producer tests.
package accesssignaltest

import (
	"net/http"
	"sync"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// Recorder is a Sink that keeps every refusal. Safe for concurrent use.
type Recorder struct {
	mu  sync.Mutex
	got []accesssignal.Refusal
}

// AccessRefused records r.
func (r *Recorder) AccessRefused(refusal accesssignal.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, refusal)
}

// Refusals is a copy of what was recorded.
func (r *Recorder) Refusals() []accesssignal.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]accesssignal.Refusal(nil), r.got...)
}

// Reset forgets what was recorded.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = nil
}

// Wrap puts sink on every request of next, with clientKey as the
// request's client key ("" for none), as the composition root does.
func Wrap(next http.Handler, sink accesssignal.Sink, clientKey string) http.Handler {
	var key accesssignal.ClientKeyFunc
	if clientKey != "" {
		key = func(*http.Request) (string, bool) { return clientKey, true }
	}
	return accesssignal.Middleware(sink, key)(next)
}
