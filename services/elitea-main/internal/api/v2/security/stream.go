package security

// The live feed of the signal list (ADR-0058 section 4, E5.12, issue 2414):
//
//	GET /api/v2/admin/security_signals/stream    text/event-stream
//
// A central viewer (security.signals.view in the administration mode) gets
// a frame for every new signal: every project and the platform partition. A
// project-only viewer (security.signals.project.view in at least one
// project) gets the frames of the projects where it holds that permission,
// and never a frame of the platform partition. A frame carries ids and enums
// only (signal_id, project_id or null, type, severity); the list reads the
// signal through the read routes, which check scope again, so even a wrong
// frame would not widen what a read returns.
//
// Each replica subscribes ONCE to the core NATS subject
// elitea.events.security.signals (events.SecuritySignalsChannel), while it
// has a viewer, and fans every message out to its viewers; each viewer
// relays only what relayFrame admits for its scope. Ingest's live feed
// (securitysignal.Feed) publishes a frame after the signal's transaction
// commits. Core NATS is at most once: a missed frame only delays the list,
// which also reads again when the stream reconnects and on a timer.

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/natsbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/ssewriter"
)

// StreamPath is the live feed route, relative to /api/v2/admin.
const StreamPath = "/security_signals/stream"

// DegradedEventType is the SSE event name of the degraded frame (issue
// 3760): the server tells the viewer that a new signal may not reach it as a
// frame, so the viewer must read the list on its own timer. The stream stays
// open and carries the frame again on every heartbeat while it holds.
const DegradedEventType = "security_signal.degraded"

// The reasons a degraded frame carries.
const (
	// DegradedPublishFailing: this replica's feed failed to publish a frame
	// recently and has not published one since (for example the live-update
	// server refuses the subject).
	DegradedPublishFailing = "publish_failing"
	// DegradedSubscriptionDown: the replica's connection to the live-update
	// server is not up, so its subscription carries nothing.
	DegradedSubscriptionDown = "subscription_down"
)

// StreamEventType is the SSE event name of a frame, and the one event type
// the subject may carry: anything else on it is dropped, payload and all.
const StreamEventType = securitysignal.FeedEventType

// The stream's timings.
const (
	// StreamRefresh is how often a viewer's scope is resolved again: the
	// central permission, and each project's permission, which is otherwise
	// remembered from the first frame of that project.
	StreamRefresh = time.Minute
	// streamHeartbeat keeps proxies from closing an idle stream.
	streamHeartbeat = 30 * time.Second
	// maxScopedProjects bounds the projects a viewer remembers between
	// refreshes; past it the memory starts over.
	maxScopedProjects = 512
	// viewerBuffer is how many messages wait for one viewer; a viewer that
	// falls further behind misses frames (its list refreshes anyway).
	viewerBuffer = 64
	// maxFrameBytes bounds a frame the relay decodes.
	maxFrameBytes = 1024
	// maxFrameType bounds a frame's type (the read route's type filter).
	maxFrameType = 128
)

// FeedSource is the live-update bus (natsbus.EventBus.Raw).
type FeedSource interface {
	Raw(ctx context.Context, channel string) (<-chan natsbus.Event, func(), error)
}

// HoldsForCaller answers whether the request's caller holds a permission,
// with no project (central) or in any project (membership).
type HoldsForCaller func(r *http.Request) (bool, error)

// StreamConfig composes the live feed route.
type StreamConfig struct {
	// Source is the bus; nil answers 503 (the live-update plane is off).
	Source FeedSource
	// Central: security.signals.view in the administration mode.
	Central HoldsForCaller
	// Member: security.signals.project.view in at least one project.
	Member HoldsForCaller
	// InProject: security.signals.project.view in that project.
	InProject HoldsInProject
	// Refresh defaults to StreamRefresh.
	Refresh time.Duration
	// Heartbeat defaults to streamHeartbeat; it is also how often a degraded
	// feed repeats its frame.
	Heartbeat time.Duration
	// Health is this replica's feed: while it has failed to publish recently
	// the stream sends the degraded frame. Nil reports healthy.
	Health *securitysignal.FeedHealth
	// Now is the clock of Health; nil means time.Now.
	Now func() time.Time
}

// Stream serves the live feed: one subscription per replica, shared by every
// viewer.
type Stream struct {
	cfg StreamConfig

	mu      sync.Mutex
	viewers map[chan natsbus.Event]struct{}
	// sub is the replica's subscription; nil while there is none.
	sub *subscription
}

// subscription is the replica's one subscription to the subject.
type subscription struct{ stop func() }

// NewStream builds the route.
func NewStream(cfg StreamConfig) *Stream {
	if cfg.Refresh <= 0 {
		cfg.Refresh = StreamRefresh
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = streamHeartbeat
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Stream{cfg: cfg, viewers: map[chan natsbus.Event]struct{}{}}
}

// Serve is the route. The scope checks run before the stream starts, so a
// refusal is a plain 403 with no stream begun.
func (s *Stream) Serve(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.cfg.Central == nil || s.cfg.Member == nil || s.cfg.InProject == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal live feed is not available")
		return
	}
	// The permission first, then the plane: a caller learns nothing about
	// the composition before it is admitted, and the route resolves the
	// administration mode in every composition (the separation matrix).
	central, allowed, err := s.scope(r)
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal stream: scope resolution failed", "err", err)
		apierr.WriteStatus(w, http.StatusInternalServerError, "could not resolve the caller's scope")
		return
	}
	if !allowed {
		apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
		return
	}
	if s.cfg.Source == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal live feed is not available")
		return
	}
	frames, leave, err := s.join()
	if err != nil {
		slog.ErrorContext(r.Context(), "security signal stream: subscribe failed", "err", err)
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the security signal live feed is not available")
		return
	}
	defer leave()
	sse, err := ssewriter.New(w)
	if err != nil {
		apierr.WriteStatus(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	s.relay(r, sse, frames, central)
}

// scope answers whether the caller is a central viewer, and whether it may
// open the stream at all (central, or a project viewer somewhere).
func (s *Stream) scope(r *http.Request) (central, allowed bool, err error) {
	central, err = s.cfg.Central(r)
	if err != nil || central {
		return central, central, err
	}
	member, err := s.cfg.Member(r)
	return false, member, err
}

func (s *Stream) relay(r *http.Request, sse *ssewriter.Writer, frames <-chan natsbus.Event, central bool) {
	ctx := r.Context()
	heartbeat := time.NewTicker(s.cfg.Heartbeat)
	defer heartbeat.Stop()
	refresh := time.NewTicker(s.cfg.Refresh)
	defer refresh.Stop()
	projects := newProjectScope(func(projectID objectids.ProjectID) bool {
		held, err := s.cfg.InProject(r, strconv.FormatInt(projectID.Int64(), 10))
		if err != nil {
			slog.DebugContext(ctx, "security signal stream: project scope resolution failed", "err", err)
		}
		return err == nil && held
	})
	_ = sse.Comment("connected")
	if !s.sendDegraded(sse) {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-frames:
			if !ok {
				// The replica's subscription ended: the client reconnects
				// and reads its list again.
				return
			}
			payload, ok := relayFrame(evt, viewerScope{central: central, holds: projects.holds})
			if !ok {
				continue
			}
			if err := sse.Event(StreamEventType, string(payload)); err != nil {
				return
			}
		case <-refresh.C:
			var allowed bool
			var err error
			central, allowed, err = s.scope(r)
			if err != nil || !allowed {
				// Revoked (or unknown): the stream ends rather than relay
				// on a scope it can no longer confirm.
				return
			}
			projects.reset()
		case <-heartbeat.C:
			if s.degradedReason() != "" {
				if !s.sendDegraded(sse) {
					return
				}
				continue
			}
			if err := sse.Comment("heartbeat"); err != nil {
				return
			}
		}
	}
}

// degradedReason is why the feed cannot be trusted to carry a new signal, or
// "": this replica's publishes failing, or its connection to the live-update
// server down. A failure on another replica's publish is not visible here;
// the viewer's reconnect read and the refresh on a failed stream still apply.
func (s *Stream) degradedReason() string {
	if s.cfg.Health.PublishFailing(s.cfg.Now()) {
		return DegradedPublishFailing
	}
	if live, ok := s.cfg.Source.(interface{ Live() bool }); ok && !live.Live() {
		return DegradedSubscriptionDown
	}
	return ""
}

// sendDegraded writes the degraded frame when the feed is degraded. It
// reports false when the viewer is gone.
func (s *Stream) sendDegraded(sse *ssewriter.Writer) bool {
	reason := s.degradedReason()
	if reason == "" {
		return true
	}
	payload, err := json.Marshal(struct {
		Reason string `json:"reason"`
	}{reason})
	if err != nil {
		return true
	}
	return sse.Event(DegradedEventType, string(payload)) == nil
}

// join adds a viewer, subscribing the replica when it is the first.
func (s *Stream) join() (<-chan natsbus.Event, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sub == nil {
		ctx, cancel := context.WithCancel(context.Background())
		msgs, unsubscribe, err := s.cfg.Source.Raw(ctx, events.SecuritySignalsChannel)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		s.sub = &subscription{stop: func() {
			unsubscribe()
			cancel()
		}}
		go s.fanOut(msgs, s.sub)
	}
	ch := make(chan natsbus.Event, viewerBuffer)
	s.viewers[ch] = struct{}{}
	var once sync.Once
	return ch, func() { once.Do(func() { s.leave(ch) }) }, nil
}

// leave removes a viewer, ending the replica's subscription with the last.
func (s *Stream) leave(ch chan natsbus.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.viewers[ch]; !ok {
		return
	}
	delete(s.viewers, ch)
	close(ch)
	if len(s.viewers) == 0 && s.sub != nil {
		s.sub.stop()
		s.sub = nil
	}
}

// fanOut hands every message of the subscription to every viewer, never
// blocking on one. When the subscription ends, every viewer's stream ends.
func (s *Stream) fanOut(msgs <-chan natsbus.Event, sub *subscription) {
	for evt := range msgs {
		s.mu.Lock()
		for ch := range s.viewers {
			select {
			case ch <- evt:
			default:
			}
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Only if this subscription is still the replica's (a newer one may
	// have replaced it after the last viewer left and another joined).
	if s.sub == sub {
		for ch := range s.viewers {
			delete(s.viewers, ch)
			close(ch)
		}
		s.sub.stop()
		s.sub = nil
	}
}

// viewerScope is what one viewer may see.
type viewerScope struct {
	// central viewers see every project and the platform partition.
	central bool
	// holds answers whether a project-only viewer holds the project
	// permission in that project.
	holds func(projectID objectids.ProjectID) bool
}

// relayFrame is the stream's filter: the payload to relay to a viewer of
// scope, or false. It is the whole rule of what reaches a browser:
//
//   - only StreamEventType, on the one subject the replica reads;
//   - only a frame that decodes to exactly the four fields, with a uuid
//     signal id, a positive project id or null, a bounded type and a known
//     severity; anything else is dropped, payload and all;
//   - a central viewer gets every frame; a project-only viewer gets a frame
//     of a project where it holds the project permission, and never one of
//     the platform partition (a null project id).
//
// The relayed payload is re-encoded from the decoded fields, so nothing the
// frame carried beyond them reaches the viewer.
func relayFrame(evt natsbus.Event, scope viewerScope) ([]byte, bool) {
	if evt.Type != StreamEventType || len(evt.Payload) > maxFrameBytes {
		return nil, false
	}
	var frame securitysignal.FeedFrame
	dec := json.NewDecoder(bytes.NewReader(evt.Payload))
	dec.DisallowUnknownFields()
	if dec.Decode(&frame) != nil || dec.More() {
		return nil, false
	}
	if !validFrame(frame) {
		return nil, false
	}
	switch {
	case scope.central:
	case frame.ProjectID == nil:
		return nil, false
	case scope.holds == nil || !scope.holds(objectids.ProjectIDFromInt64((*frame.ProjectID).Int64())):
		return nil, false
	}
	out, err := json.Marshal(frame)
	if err != nil {
		return nil, false
	}
	return out, true
}

func validFrame(f securitysignal.FeedFrame) bool {
	if _, err := uuid.Parse(f.SignalID); err != nil || len(f.SignalID) != 36 {
		return false
	}
	if f.ProjectID != nil && *f.ProjectID <= 0 {
		return false
	}
	if f.Type == "" || len(f.Type) > maxFrameType || !utf8.ValidString(f.Type) {
		return false
	}
	for _, r := range f.Type {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '_' {
			return false
		}
	}
	return slices.Contains(severities, f.Severity)
}

// projectScope remembers a project-only viewer's answer per project until
// the next refresh, bounded by maxScopedProjects.
type projectScope struct {
	resolve func(projectID objectids.ProjectID) bool
	held    map[int64]bool
}

func newProjectScope(resolve func(objectids.ProjectID) bool) *projectScope {
	return &projectScope{resolve: resolve, held: map[int64]bool{}}
}

func (p *projectScope) holds(projectID objectids.ProjectID) bool {
	if held, ok := p.held[projectID.Int64()]; ok {
		return held
	}
	if len(p.held) >= maxScopedProjects {
		p.reset()
	}
	held := p.resolve(projectID)
	p.held[projectID.Int64()] = held
	return held
}

func (p *projectScope) reset() { p.held = map[int64]bool{} }
