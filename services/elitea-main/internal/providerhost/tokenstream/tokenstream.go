// Package tokenstream relays a provider invocation's answer, as the
// provider writes it, to the browser of the user who invoked it (issue
// #3975).
//
// THE PATH, platform-wide, for every provider tool that streams an answer
// (Inventory's investigate, DeepWiki's ask) with no change per provider:
//
//	engine sidecar ──token/usage──▶ sub-application host (elitea.engine.v1, pod-local socket)
//	host ──InvokeEvent{token|usage|terminal}──▶ elitea-main (elitea.subapp.v1 Invoke with
//	    stream_tokens, gRPC over mutual TLS: the same hop the facade's invoke takes)
//	elitea-main ──provider_token / provider_token_end──▶ NATS
//	    elitea.events.project.<id>.provider_tokens (MAIN, elitea-main only)
//	every replica's project SSE stream ──▶ the invoking user's browser
//	    (GET /events/prompt_lib/{project}, audience-scoped)
//
// The replica that accepted the invoke holds the provider's token stream (the
// host runs the invocation on the replica the invoke reached, so the stream
// is already where the tokens are); the browser's SSE connection may be on
// any replica, which is what NATS is for. Nothing here is a second bus: the
// frames ride the project event stream the web app already follows.
//
// IT IS A PREVIEW. Delivery is at most once (core NATS, live only), and the
// relay never waits for a reader. The poll stays the whole answer: every
// fragment is also in the invocation's read-once events, and the terminal
// document is the answer the browser keeps. A frame's `seq` lets the browser
// see a lost frame and fall back to the poll's copy. Nothing here is stored.
//
// AUTHORISATION. A frame names one audience, the invoking user; the stream
// route relays it to that user only and strips the audience. The stream route
// is itself gated on the project.
package tokenstream

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
)

// The frames of the provider token family (events.ProviderTokensChannel).
const (
	// EventToken carries a fragment of the answer:
	// {invocation_id, seq, text, audience}.
	EventToken = "provider_token"
	// EventEnd closes an invocation's frames, once: {invocation_id, seq,
	// status, complete, tokens_in?, tokens_out?, duration_ms?, audience}.
	// `complete` is false when the provider's stream broke before the
	// invocation ended, or the host cut it short (the browser then reads the
	// rest through the poll).
	EventEnd = "provider_token_end"
)

const (
	// DefaultFlushEvery coalesces the fragments that arrive close together
	// into one frame: an answer is hundreds of fragments of a few
	// characters, and one NATS message and one SSE frame each would cost far
	// more than the text. 50 ms is below what a reader notices.
	DefaultFlushEvery = 50 * time.Millisecond
	// DefaultMaxStreams bounds the token streams one replica holds at once.
	// Past it an invoke asks for no stream and the browser reads the answer
	// through the poll, as it did before #3975.
	DefaultMaxStreams = 256
	// MaxLifetime bounds one token stream. An answer takes minutes; a stream
	// still open after this is given up (its invocation goes on, and the poll
	// reads it).
	MaxLifetime = 30 * time.Minute
)

// Relay publishes the token streams the provider hops hand it.
type Relay struct {
	bus        events.Bus
	slots      chan struct{}
	flushEvery time.Duration
	logger     *slog.Logger
}

// Option configures a Relay.
type Option func(*Relay)

// WithFlushEvery sets how long fragments are coalesced (tests).
func WithFlushEvery(every time.Duration) Option {
	return func(r *Relay) { r.flushEvery = every }
}

// WithMaxStreams sets how many token streams the relay holds at once.
func WithMaxStreams(n int) Option {
	return func(r *Relay) { r.slots = make(chan struct{}, max(n, 1)) }
}

// New builds a relay over the live-update bus.
func New(bus events.Bus, logger *slog.Logger, options ...Option) *Relay {
	if logger == nil {
		logger = slog.Default()
	}
	r := &Relay{bus: bus, slots: make(chan struct{}, DefaultMaxStreams), flushEvery: DefaultFlushEvery, logger: logger}
	for _, option := range options {
		option(r)
	}
	return r
}

// Acquire reserves room for one token stream; false when the relay holds as
// many as it may. A reservation is given back by Relay's end, or by Release
// when the stream never started.
func (r *Relay) Acquire() bool {
	if r == nil {
		return false
	}
	select {
	case r.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release gives back a reservation whose stream never started.
func (r *Relay) Release() {
	select {
	case <-r.slots:
	default:
	}
}

// Target names whose answer a stream carries and who may read it.
type Target struct {
	ProjectID    string
	UserID       objectids.UserID
	InvocationID string
}

// UserID parses the facade's caller id: a positive integer, or false (no
// audience can be named, so no stream is asked for).
func UserID(raw string) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

// Recv reads the next event of the provider's token stream (the gRPC
// stream's Recv).
type Recv func() (*subappv1.InvokeEvent, error)

// Run relays one token stream until it ends, then gives back its
// reservation. It publishes the fragments coalesced every flushEvery, and
// one end frame last, whatever ended the stream. The caller runs it on its
// own goroutine; ctx bounds it (MaxLifetime) and cancelling ctx ends the
// provider's stream.
func (r *Relay) Run(ctx context.Context, target Target, recv Recv) {
	defer r.Release()
	type received struct {
		event *subappv1.InvokeEvent
		err   error
	}
	incoming := make(chan received)
	go func() {
		defer close(incoming)
		for {
			event, err := recv()
			select {
			case incoming <- received{event, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var (
		pending string
		seq     int64
		usage   *subappv1.TokenUsage
		ticker  = time.NewTicker(r.flushEvery)
	)
	defer ticker.Stop()
	// Detached: the last frames go out even when the stream's own lifetime
	// is what ended it. A frame that was not published keeps its seq, so a
	// failure is never read as a lost frame.
	detached := context.WithoutCancel(ctx)
	flush := func() {
		if pending == "" {
			return
		}
		if r.publish(detached, target, EventToken, map[string]any{"seq": seq, "text": pending}) {
			seq++
		}
		pending = ""
	}
	end := func(status string, complete bool) {
		flush()
		frame := map[string]any{"seq": seq, "status": status, "complete": complete}
		if usage != nil {
			frame["tokens_in"] = usage.GetTokensIn()
			frame["tokens_out"] = usage.GetTokensOut()
			frame["duration_ms"] = usage.GetDurationMs()
		}
		r.publish(detached, target, EventEnd, frame)
	}
	for {
		select {
		case <-ticker.C:
			flush()
		case <-ctx.Done():
			end("", false)
			return
		case got, ok := <-incoming:
			if !ok {
				end("", false)
				return
			}
			if got.err != nil {
				if !errors.Is(got.err, io.EOF) && ctx.Err() == nil {
					r.logger.Warn("a provider token stream broke; the browser reads the answer through the poll",
						"invocation", target.InvocationID, "error", got.err)
				}
				end("", false)
				return
			}
			event := got.event
			switch {
			case event.GetTerminal():
				end(event.GetStatus(), true)
				return
			case event.GetUsage() != nil:
				usage = event.GetUsage()
			case event.GetToken() != nil:
				pending += event.GetToken().GetText()
			}
		}
	}
}

// publish sends one frame to the invoking user's audience; false when the
// bus refused it.
func (r *Relay) publish(ctx context.Context, target Target, eventType string, frame map[string]any) bool {
	frame["invocation_id"] = target.InvocationID
	frame["audience"] = []objectids.UserID{target.UserID}
	if err := r.bus.Publish(ctx, events.ProviderTokensChannel(target.ProjectID), eventType, frame); err != nil {
		r.logger.Debug("a provider token frame was not published", "type", eventType, "invocation", target.InvocationID, "error", err)
		return false
	}
	return true
}
