package executions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationnotice"
)

const (
	// delegationStampTimeout bounds one viewer lookup for a delegation notice.
	delegationStampTimeout = 2 * time.Second
	defaultReplayBatchSize = 100
	maxSSEEventBytes       = 64 * 1024
	// An authorization decision covers at most one already-fetched replay
	// batch. That batch is written under this deadline. A full batch is
	// reauthorized immediately before the next fetch; a partial batch enters
	// the two-second waiter before reauthorization. The revocation exposure is
	// therefore bounded by the already-authorized batch and its write deadline,
	// not by the idle polling interval alone.
	defaultSSEWriteTimeout         = 10 * time.Second
	defaultSSEAuthorizationTimeout = 2 * time.Second
	defaultSSEReauthorizeInterval  = 2 * time.Second
)

var (
	ErrExecutionEventsForbidden = errors.New("execution events are forbidden")
	ErrInvalidEventStream       = errors.New("invalid durable execution event stream")
	errSSEAuthorizationBusy     = errors.New("execution event authorization capacity is busy")
)

type DurableEvent struct {
	Cursor uint64
	Type   string
	Data   json.RawMessage
	// Participant is the chat participant an agent run answers as (shared
	// 0227); nil for any other execution and for a run admitted before it.
	// The handler stamps it on the run's node events and derives the
	// `agent_state` frames from them (participant_frames.go).
	Participant *EventParticipant
}

// EventParticipant is who speaks in an agent run and whom the answer is for.
type EventParticipant struct {
	ID objectids.ParticipantID
	// AddressedTo is the answer's addressees; empty is everyone.
	AddressedTo []objectids.ParticipantID
}

type EventRepository interface {
	Replay(ctx context.Context, projectID, executionID string, afterCursor uint64, limit int) ([]DurableEvent, error)
}

// EventStateSource is implemented by a repository that can read the events
// at and before a cursor (newest `limit`, oldest first). A resumed stream
// reads them to restate the participant's current state (participant_frames.go).
type EventStateSource interface {
	Preceding(ctx context.Context, projectID, executionID string, throughCursor uint64, limit int) ([]DurableEvent, error)
}

// maxStateSeedEvents bounds the look-back of a resumed stream for its
// participant's state: a longer run of state-inert frames (chunks of one
// answer) leaves the state of the frame that started them unrestated.
const maxStateSeedEvents = 64

// ReplayWaiter is only a bounded wakeup/heartbeat mechanism. A wake carries no
// payload and is never authoritative; the handler always replays from the
// durable repository after it returns.
type ReplayWaiter interface {
	Wait(ctx context.Context, projectID, executionID string, afterCursor uint64) (heartbeat bool, err error)
}

type EventAuthorizer interface {
	AuthorizeExecutionEvents(ctx context.Context, projectID, executionID string) error
}

type EventHandler struct {
	authorizer             EventAuthorizer
	repository             EventRepository
	waiter                 ReplayWaiter
	batchSize              int
	writeTimeout           time.Duration
	authorizationTimeout   time.Duration
	reauthorizeInterval    time.Duration
	now                    func() time.Time
	authorizationAdmission *sseAuthorizationGate
	admission              *sseAdmissionGate
	// delegationReviewer stamps what the viewer may do about a delegation
	// notice (#2161). Nil serves notices unstamped.
	delegationReviewer delegationnotice.Reviewer
}

// WithDelegationReviewer sets who answers what a viewer may do about a refused
// or narrowed delegation. A nil reviewer leaves it unset (the typed nil trap:
// the caller passes the interface only when it holds one).
func (h *EventHandler) WithDelegationReviewer(reviewer delegationnotice.Reviewer) *EventHandler {
	h.delegationReviewer = reviewer
	return h
}

func NewEventHandler(authorizer EventAuthorizer, repository EventRepository, waiter ReplayWaiter) (*EventHandler, error) {
	return NewEventHandlerWithReplayCapacity(
		authorizer,
		repository,
		waiter,
		defaultMaxSSEAuthorizations,
	)
}

// NewEventHandlerWithReplayCapacity binds authorization concurrency to the
// database capacity that serves both execution-policy lookup and durable
// replay. Stream lifetime limits remain the built-in defaults.
func NewEventHandlerWithReplayCapacity(
	authorizer EventAuthorizer,
	repository EventRepository,
	waiter ReplayWaiter,
	replayCapacity int,
) (*EventHandler, error) {
	return NewEventHandlerWithStreamLimits(
		authorizer,
		repository,
		waiter,
		replayCapacity,
		DefaultSSEStreamLimits(),
	)
}

// NewEventHandlerWithStreamLimits binds authorization concurrency to the
// database capacity that serves both execution-policy lookup and durable
// replay, and takes the stream lifetime profile explicitly. The zero profile
// keeps the built-in defaults.
func NewEventHandlerWithStreamLimits(
	authorizer EventAuthorizer,
	repository EventRepository,
	waiter ReplayWaiter,
	replayCapacity int,
	limits SSEStreamLimits,
) (*EventHandler, error) {
	if authorizer == nil || repository == nil || waiter == nil {
		return nil, errors.New("event authorizer, repository and waiter are required")
	}
	if limits == (SSEStreamLimits{}) {
		limits = DefaultSSEStreamLimits()
	}
	admission := newSSEAdmissionGate(
		limits.MaxStreams,
		limits.MaxPerPrincipal,
		limits.MaxPerProject,
	)
	if admission == nil {
		return nil, errors.New("event stream admission profile is invalid")
	}
	authorizationAdmission := newSSEAuthorizationGate(
		replayCapacity,
		defaultMaxSSEAuthorizationsPerPrincipal,
	)
	if authorizationAdmission == nil {
		return nil, errors.New("event stream authorization profile is invalid")
	}
	return &EventHandler{
		authorizer:             authorizer,
		repository:             repository,
		waiter:                 waiter,
		batchSize:              defaultReplayBatchSize,
		writeTimeout:           defaultSSEWriteTimeout,
		authorizationTimeout:   defaultSSEAuthorizationTimeout,
		reauthorizeInterval:    defaultSSEReauthorizeInterval,
		now:                    time.Now,
		authorizationAdmission: authorizationAdmission,
		admission:              admission,
	}, nil
}

func (h *EventHandler) Stream(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	executionID := chi.URLParam(r, "executionID")
	if projectID == "" || executionID == "" {
		http.Error(w, "project and execution are required", http.StatusBadRequest)
		return
	}
	principalID, ok := sseOwningPrincipalID(r.Context())
	if !ok {
		http.Error(w, "runtime authentication required", http.StatusUnauthorized)
		return
	}
	if err := h.authorizeInitial(r.Context(), principalID, projectID, executionID); err != nil {
		if errors.Is(err, ErrExecutionEventsForbidden) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if errors.Is(err, errSSEAuthorizationBusy) {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "event authorization capacity is busy", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "authorization failed", http.StatusInternalServerError)
		return
	}

	cursor, err := requestedCursor(r)
	if err != nil {
		http.Error(w, "invalid event cursor", http.StatusBadRequest)
		return
	}
	release, admitted := h.admission.acquire(principalID, projectID)
	if !admitted {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "too many active event streams", http.StatusTooManyRequests)
		return
	}
	defer release()

	initial, err := h.repository.Replay(r.Context(), projectID, executionID, cursor, h.batchSize)
	if err != nil {
		http.Error(w, "event replay failed", http.StatusInternalServerError)
		return
	}

	stream, err := newBoundedSSEWriter(w, h.writeTimeout)
	if err != nil {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := stream.writeAndFlush(func() error {
		w.WriteHeader(http.StatusOK)
		if len(initial) == 0 {
			_, err := fmt.Fprint(w, ": connected\n\n")
			return err
		}
		return nil
	}); err != nil {
		return
	}

	events := initial
	// One question per calling agent for the life of the stream.
	reviewer := delegationnotice.Cached(h.delegationReviewer)
	projectGUID, _ := objectids.Param[objectids.ProjectID](projectID)
	viewerID, _ := objectids.ParseUserID(principalID)
	var states participantStates
	var seed *DurableEvent
	if source, ok := h.repository.(EventStateSource); ok && cursor > 0 {
		// Best effort: a failed look-back only leaves the state unrestated.
		if before, err := source.Preceding(r.Context(), projectID, executionID, cursor, maxStateSeedEvents); err == nil {
			seed = states.seed(before)
		}
	}
	if seed != nil {
		if err := stream.writeAndFlush(func() error { return writeDerivedFrame(w, *seed) }); err != nil {
			return
		}
	}
	var lastAuthCheck time.Time
	for {
		if len(events) > 0 {
			// A delegation notice is stamped for the viewer BEFORE the write
			// deadline is armed: the lookup is a database read, and a slow one
			// must not eat the write's time (a display decoration never tears
			// the stream down).
			events = stampDelegationNotices(r.Context(), events, projectGUID, viewerID, reviewer)
			if err := stream.writeAndFlush(func() error {
				for _, event := range events {
					if event.Cursor <= cursor || validateDurableEvent(event) != nil {
						return ErrInvalidEventStream
					}
					stamped, state := states.stamp(event)
					if err := writeDurableEvent(w, stamped); err != nil {
						return err
					}
					// The derived state frame follows its cause with no SSE id,
					// so cursors stay strictly increasing and the client's
					// resume cursor stays at the cause: a client that resumes
					// after it skips the state, and the next transition (or the
					// resume seed) restates it.
					if state != nil {
						if err := writeDerivedFrame(w, *state); err != nil {
							return err
						}
					}
					cursor = event.Cursor
				}
				return nil
			}); err != nil {
				return
			}
		}

		if len(events) == h.batchSize {
			if err := h.reauthorize(r.Context(), principalID, projectID, executionID); err != nil {
				return
			}
			lastAuthCheck = h.currentTime()
			events, err = h.repository.Replay(r.Context(), projectID, executionID, cursor, h.batchSize)
			if err != nil {
				return
			}
			continue
		}

		heartbeat, err := h.waiter.Wait(r.Context(), projectID, executionID, cursor)
		if err != nil {
			return
		}
		// Project suspension or role revocation closes the stream before another
		// repository fetch. Reauthorization is time-gated to at most once per
		// two-second revocation window after the first post-wake check so rapid
		// NATS bursts do not multiply DB QPS, while still failing closed on the
		// first wake/tick and as soon as the 2s window expires.
		if lastAuthCheck.IsZero() || h.currentTime().Sub(lastAuthCheck) >= h.effectiveReauthorizeInterval() {
			if err := h.reauthorize(r.Context(), principalID, projectID, executionID); err != nil {
				return
			}
			lastAuthCheck = h.currentTime()
		}
		if heartbeat {
			if err := stream.writeAndFlush(func() error {
				_, writeErr := fmt.Fprint(w, ": heartbeat\n\n")
				return writeErr
			}); err != nil {
				return
			}
		}
		events, err = h.repository.Replay(r.Context(), projectID, executionID, cursor, h.batchSize)
		if err != nil {
			return
		}
	}
}

func (h *EventHandler) currentTime() time.Time {
	if h != nil && h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *EventHandler) effectiveReauthorizeInterval() time.Duration {
	if h != nil && h.reauthorizeInterval > 0 {
		return h.reauthorizeInterval
	}
	return defaultSSEReauthorizeInterval
}

func (h *EventHandler) authorizeInitial(
	ctx context.Context,
	principalID,
	projectID,
	executionID string,
) error {
	if h == nil || h.authorizer == nil || h.authorizationAdmission == nil ||
		h.authorizationTimeout <= 0 || ctx == nil || principalID == "" {
		return errors.New("event stream authorization is unavailable")
	}
	release, admitted := h.authorizationAdmission.acquire(principalID)
	if !admitted {
		return errSSEAuthorizationBusy
	}
	defer release()

	authorizationContext, cancel := context.WithTimeout(ctx, h.authorizationTimeout)
	defer cancel()
	return h.authorizer.AuthorizeExecutionEvents(authorizationContext, projectID, executionID)
}

func (h *EventHandler) reauthorize(
	ctx context.Context,
	principalID,
	projectID,
	executionID string,
) error {
	if h == nil || h.authorizer == nil || h.authorizationAdmission == nil ||
		h.authorizationTimeout <= 0 || ctx == nil || principalID == "" {
		return errors.New("event stream authorization is unavailable")
	}
	authorizationContext, cancel := context.WithTimeout(ctx, h.authorizationTimeout)
	defer cancel()
	release, err := h.authorizationAdmission.acquireContext(
		authorizationContext,
		principalID,
	)
	if err != nil {
		return err
	}
	defer release()
	return h.authorizer.AuthorizeExecutionEvents(authorizationContext, projectID, executionID)
}

type boundedSSEWriter struct {
	controller *http.ResponseController
	timeout    time.Duration
}

func newBoundedSSEWriter(response http.ResponseWriter, timeout time.Duration) (*boundedSSEWriter, error) {
	if response == nil || timeout <= 0 {
		return nil, errors.New("bounded SSE writer configuration is invalid")
	}
	if !supportsResponseFlush(response) {
		return nil, errors.New("SSE response does not support flushing")
	}
	controller := http.NewResponseController(response)
	// Clear the public server's request-wide WriteTimeout before streaming.
	// Every actual write below installs its own short deadline and clears it
	// after the flush, so an idle but healthy SSE connection remains long-lived.
	if err := controller.SetWriteDeadline(time.Time{}); err != nil {
		return nil, fmt.Errorf("clear inherited SSE write deadline: %w", err)
	}
	return &boundedSSEWriter{controller: controller, timeout: timeout}, nil
}

func supportsResponseFlush(response http.ResponseWriter) bool {
	for depth := 0; depth < 16 && response != nil; depth++ {
		if _, ok := response.(interface{ FlushError() error }); ok {
			return true
		}
		if _, ok := response.(http.Flusher); ok {
			return true
		}
		unwrapper, ok := response.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		next := unwrapper.Unwrap()
		if next == response {
			return false
		}
		response = next
	}
	return false
}

func (w *boundedSSEWriter) writeAndFlush(write func() error) error {
	if write == nil {
		return errors.New("SSE write is required")
	}
	if err := w.controller.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil {
		return err
	}
	writeErr := write()
	flushErr := w.controller.Flush()
	clearErr := w.controller.SetWriteDeadline(time.Time{})
	return errors.Join(writeErr, flushErr, clearErr)
}

func requestedCursor(r *http.Request) (uint64, error) {
	header := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	query := strings.TrimSpace(r.URL.Query().Get("cursor"))
	if header != "" && query != "" && header != query {
		return 0, errors.New("conflicting event cursors")
	}
	value := header
	if value == "" {
		value = query
	}
	if value == "" {
		return 0, nil
	}
	return strconv.ParseUint(value, 10, 64)
}

// stampDelegationNotices returns the batch with each delegation notice stamped
// for the viewer (`can_review`, and who to ask). Only a node event that names
// the notice is touched, under its own bounded context; a lookup that fails or
// is slow serves the notice as stored.
func stampDelegationNotices(ctx context.Context, events []DurableEvent, project objectids.ProjectID, viewer objectids.UserID, reviewer delegationnotice.Reviewer) []DurableEvent {
	if reviewer == nil {
		return events
	}
	var stamped []DurableEvent
	for i, event := range events {
		if event.Type != nodeEventType || !bytes.Contains(event.Data, delegationnotice.FrameMarker) {
			continue
		}
		if stamped == nil {
			stamped = append([]DurableEvent(nil), events...)
		}
		lookup, cancel := context.WithTimeout(ctx, delegationStampTimeout)
		stamped[i].Data = delegationnotice.StampFrame(lookup, event.Data, project, viewer, reviewer)
		cancel()
	}
	if stamped == nil {
		return events
	}
	return stamped
}

func validateDurableEvent(event DurableEvent) error {
	if event.Cursor == 0 || event.Type == "" || strings.ContainsAny(event.Type, "\r\n") || len(event.Data) == 0 || len(event.Data) > maxSSEEventBytes || !json.Valid(event.Data) {
		return ErrInvalidEventStream
	}
	return nil
}

func writeDurableEvent(w http.ResponseWriter, event DurableEvent) error {
	data := []byte(event.Data)
	if !isCompactSingleLineJSON(data) {
		var compact bytes.Buffer
		if err := json.Compact(&compact, data); err != nil {
			return err
		}
		data = compact.Bytes()
	}
	if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: ", event.Cursor, event.Type); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err := fmt.Fprint(w, "\n\n")
	return err
}

// writeDerivedFrame writes a derived state frame with no SSE id: a derived
// frame has no cursor of its own, and a repeated or lower id would break the
// strictly increasing cursor order or move the client's resume cursor back.
func writeDerivedFrame(w http.ResponseWriter, event DurableEvent) error {
	if event.Type == "" || strings.ContainsAny(event.Type, "\r\n") || !isCompactSingleLineJSON(event.Data) {
		return ErrInvalidEventStream
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: ", event.Type); err != nil {
		return err
	}
	if _, err := w.Write(event.Data); err != nil {
		return err
	}
	_, err := fmt.Fprint(w, "\n\n")
	return err
}

func isCompactSingleLineJSON(data []byte) bool {
	inString := false
	escaped := false
	for _, value := range data {
		if inString {
			switch {
			case escaped:
				escaped = false
			case value == '\\':
				escaped = true
			case value == '"':
				inString = false
			}
			continue
		}
		switch value {
		case '"':
			inString = true
		case ' ', '\t', '\n', '\r':
			return false
		}
	}
	return json.Valid(data)
}
