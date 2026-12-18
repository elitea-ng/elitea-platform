package spi

import "sync"

// The live answer of one invocation (issue #3975).
//
// An invocation's answer fragments (Context.Token) are written to the
// invocation's read-once event list, which every poll drains, on whichever
// replica it lands. A caller that wants the answer AS IT IS WRITTEN — the
// browser's token stream, through elitea-main — asks for it when it invokes
// (InvokeRequest.stream_tokens), and only the process that runs the
// invocation has it: the tap is attached at registration and fed by the run
// in this process, never through the store.
//
// THE TAP NEVER HOLDS UP THE RUN. A fragment is offered without waiting; a
// tap whose reader has fallen a whole buffer behind (or went away) is CUT:
// nothing more is offered to it, so what it carried is always a prefix of
// the answer and never an answer with a gap in it. A reader of a cut tap
// still gets the terminal event, and reads the rest of the answer through the
// poll, which loses nothing.

// TokenTapCapacity is how many events a tap holds for a reader that is
// behind. An answer is at most a few thousand fragments (the engines cap one
// at 4096 output tokens), and a gRPC stream drains them as fast as they come.
const TokenTapCapacity = 4096

// TokenUsage is what one answer cost (elitea.engine.v1.TokenUsage): the
// model's tokens and the tool's wall time.
type TokenUsage struct {
	TokensIn   int64
	TokensOut  int64
	DurationMS int64
}

// TapEvent is one event of a token stream: a fragment of the answer, or the
// usage when Usage is set.
type TapEvent struct {
	Text  string
	Usage *TokenUsage
}

// TokenTap is one invocation's live answer: fed by the run, read by one
// token stream.
type TokenTap struct {
	events chan TapEvent
	done   chan struct{}

	mu     sync.Mutex
	cut    bool
	ended  bool
	status string
}

// NewTokenTap returns a tap that holds up to capacity events for its reader.
func NewTokenTap(capacity int) *TokenTap {
	return &TokenTap{events: make(chan TapEvent, max(capacity, 1)), done: make(chan struct{})}
}

// Events delivers the fragments and the usage in the order the run produced
// them.
func (t *TokenTap) Events() <-chan TapEvent { return t.events }

// Done is closed once the invocation has ended. Every event offered before
// it is already in Events.
func (t *TokenTap) Done() <-chan struct{} { return t.done }

// Status is the invocation's final wire status (Completed, Error), once Done
// is closed.
func (t *TokenTap) Status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Cut reports whether the tap stopped carrying the answer before its end.
func (t *TokenTap) Cut() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cut
}

// offer queues one event without waiting. A full buffer cuts the tap.
func (t *TokenTap) offer(event TapEvent) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cut || t.ended {
		return
	}
	select {
	case t.events <- event:
	default:
		t.cut = true
	}
}

// Detach cuts the tap: its reader went away, so nothing more is queued.
func (t *TokenTap) Detach() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cut = true
}

// finish records the final status and closes Done, once.
func (t *TokenTap) finish(result map[string]any) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return
	}
	t.ended = true
	t.status, _ = result["status"].(string)
	close(t.done)
}
