package exporttest

// HECReceiver is an in-process Splunk HTTP Event Collector mock (ADR-0058
// E4.7, issue 2394; reused by the Splunk recipe of E4.10, issue 2397). It
// implements the two endpoints a splunk_hec sink calls:
//
//   - POST /services/collector/event: a stream of concatenated HEC event
//     objects, "Authorization: Splunk <token>". With acknowledgement on, a
//     request must carry X-Splunk-Request-Channel and is answered
//     {"text":"Success","code":0,"ackId":N}, N counting per channel from 0.
//   - POST /services/collector/ack?channel=<id> with {"acks":[ids]}:
//     {"acks":{"<id>":true|false}}. A status read true is DELETED, as Splunk
//     deletes it: asking again answers false. That delete-on-read is what
//     makes a relay that stopped between the read and its commit send the
//     batch again.
//
// Switches delay an acknowledgement (DelayAcks), withhold it (WithholdAcks)
// or turn acknowledgement off (AckDisabled, Splunk Cloud Platform for this
// kind of sender). It counts the requests to each endpoint.

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// HECEvent is one HEC event object as received.
type HECEvent struct {
	Time       json.Number     `json:"time"`
	Host       string          `json:"host"`
	Source     string          `json:"source"`
	Sourcetype string          `json:"sourcetype"`
	Index      string          `json:"index"`
	Event      json.RawMessage `json:"event"`
	// EventID is event.event_id; Channel the request's channel.
	EventID string `json:"-"`
	Channel string `json:"-"`
}

// HECReceiver is the mock.
type HECReceiver struct {
	s     *server
	token string

	mu sync.Mutex
	// ack: acknowledgement on (Splunk Enterprise).
	ack bool
	// omitAckIDs: a channel is accepted and no ackId answered.
	omitAckIDs bool
	// delay is how long after the request an ack id becomes true.
	delay time.Duration
	// withhold: no ack id becomes true.
	withhold bool
	channels map[string]*hecChannel
	events   []HECEvent
	// eventRequests and ackRequests count the requests to each endpoint;
	// authFailures those refused for the token.
	eventRequests, ackRequests, authFailures int
	// trueReads counts the statuses answered true (and deleted).
	trueReads int
	// refused are event ids whose request is answered 400 code 6 (invalid
	// data format): a content refusal.
	refused map[string]bool
	now     func() time.Time
}

// SetClock replaces the clock the acknowledgement delay is measured on.
func (h *HECReceiver) SetClock(now func() time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = now
}

type hecChannel struct {
	next int64
	// at is when each outstanding ack id becomes true.
	at map[int64]time.Time
}

// NewHECReceiver starts a HEC mock that takes the token, with
// acknowledgement on.
func NewHECReceiver(t *testing.T, token string) *HECReceiver {
	t.Helper()
	h := &HECReceiver{token: token, ack: true, channels: map[string]*hecChannel{}, now: time.Now}
	h.s = start(t, http.HandlerFunc(h.ServeHTTP))
	return h
}

// URL is the event endpoint.
func (h *HECReceiver) URL() string { return h.s.URL() + "/services/collector/event" }

// AckDisabled turns the indexer acknowledgement off: no channel is
// required, no ackId is answered, the ack endpoint answers 400 code 14.
func (h *HECReceiver) AckDisabled() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ack = false
}

// AckIDsOmitted makes the mock a token without acknowledgement that a
// sink with ack: required reaches: the channel is accepted, the events are
// indexed, and the answer has no ackId.
func (h *HECReceiver) AckIDsOmitted() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ack, h.omitAckIDs = false, true
}

// DelayAcks makes each ack id true d after its request.
func (h *HECReceiver) DelayAcks(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.delay = d
}

// WithholdAcks makes no ack id true until ReleaseAcks.
func (h *HECReceiver) WithholdAcks() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.withhold = true
}

// ReleaseAcks ends WithholdAcks.
func (h *HECReceiver) ReleaseAcks() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.withhold = false
}

// RefuseEvent answers 400 code 6 (invalid data format, a content refusal)
// to any event request holding the event id; nothing of it is recorded.
func (h *HECReceiver) RefuseEvent(eventID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.refused == nil {
		h.refused = map[string]bool{}
	}
	h.refused[eventID] = true
}

// Stop closes the listener; the received events and the acknowledgement
// state are kept.
func (h *HECReceiver) Stop(t *testing.T) error { return h.s.Stop(t) }

// Restart brings the mock back on a fresh loopback listener with its state
// kept. The URL changes.
func (h *HECReceiver) Restart(t *testing.T) { h.s.Restart(t, http.HandlerFunc(h.ServeHTTP)) }

// SetStatus scripts the next answers of the event endpoint.
func (h *HECReceiver) SetStatus(codes ...int) { h.s.SetStatus(codes...) }

// Events are the received events, in order, duplicates included.
func (h *HECReceiver) Events() []HECEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]HECEvent(nil), h.events...)
}

// Delivered is how many times the event id was received.
func (h *HECReceiver) Delivered(eventID string) int {
	n := 0
	for _, e := range h.Events() {
		if e.EventID == eventID {
			n++
		}
	}
	return n
}

// Channels are the distinct channels events arrived on, in first-use order.
func (h *HECReceiver) Channels() []string {
	var out []string
	for _, e := range h.Events() {
		if e.Channel != "" && (len(out) == 0 || out[len(out)-1] != e.Channel) {
			out = append(out, e.Channel)
		}
	}
	return out
}

// EventRequests, AckRequests, AuthFailures and TrueReads are the counters.
func (h *HECReceiver) EventRequests() int { h.mu.Lock(); defer h.mu.Unlock(); return h.eventRequests }
func (h *HECReceiver) AckRequests() int   { h.mu.Lock(); defer h.mu.Unlock(); return h.ackRequests }
func (h *HECReceiver) AuthFailures() int  { h.mu.Lock(); defer h.mu.Unlock(); return h.authFailures }
func (h *HECReceiver) TrueReads() int     { h.mu.Lock(); defer h.mu.Unlock(); return h.trueReads }

// ServeHTTP implements both endpoints.
func (h *HECReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "Invalid data format", "code": 6})
		return
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/services/collector/event"):
		h.serveEvent(w, r, body)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/services/collector/ack"):
		h.serveAck(w, r, body)
	default:
		hecAnswer(w, http.StatusNotFound, map[string]any{"text": "The requested URL was not found on this server.", "code": 404})
	}
}

func (h *HECReceiver) authorized(r *http.Request) bool {
	want := "Splunk " + h.token
	got := r.Header.Get("Authorization")
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (h *HECReceiver) serveEvent(w http.ResponseWriter, r *http.Request, body []byte) {
	h.mu.Lock()
	h.eventRequests++
	h.mu.Unlock()
	if code, scripted := h.s.nextStatus(); scripted && code != http.StatusOK {
		w.WriteHeader(code)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.authorized(r) {
		h.authFailures++
		hecAnswer(w, http.StatusUnauthorized, map[string]any{"text": "Invalid authorization", "code": 3})
		return
	}
	channel := r.Header.Get("X-Splunk-Request-Channel")
	if !h.ack && channel != "" && !h.omitAckIDs {
		// Splunk ignores a channel without acknowledgement; the sink must
		// not send one with ack: off, so the mock refuses it.
		hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "Unexpected channel", "code": 11})
		return
	}
	if h.ack && channel == "" {
		hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "Data channel is missing", "code": 10})
		return
	}
	events, err := parseHECEvents(body)
	if err != nil {
		hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "Invalid data format", "code": 6})
		return
	}
	for i := range events {
		if h.refused[events[i].EventID] {
			hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "Invalid data format", "code": 6})
			return
		}
		events[i].Channel = channel
	}
	h.events = append(h.events, events...)
	if !h.ack {
		hecAnswer(w, http.StatusOK, map[string]any{"text": "Success", "code": 0})
		return
	}
	c := h.channels[channel]
	if c == nil {
		c = &hecChannel{at: map[int64]time.Time{}}
		h.channels[channel] = c
	}
	id := c.next
	c.next++
	c.at[id] = h.now().Add(h.delay)
	hecAnswer(w, http.StatusOK, map[string]any{"text": "Success", "code": 0, "ackId": id})
}

func (h *HECReceiver) serveAck(w http.ResponseWriter, r *http.Request, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ackRequests++
	if !h.authorized(r) {
		h.authFailures++
		hecAnswer(w, http.StatusUnauthorized, map[string]any{"text": "Invalid authorization", "code": 3})
		return
	}
	if !h.ack {
		hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "ACK is disabled", "code": 14})
		return
	}
	channel := r.URL.Query().Get("channel")
	if channel == "" {
		channel = r.Header.Get("X-Splunk-Request-Channel")
	}
	var req struct {
		Acks []int64 `json:"acks"`
	}
	if channel == "" || json.Unmarshal(body, &req) != nil {
		hecAnswer(w, http.StatusBadRequest, map[string]any{"text": "Invalid data format", "code": 6})
		return
	}
	c := h.channels[channel]
	out := map[string]bool{}
	for _, id := range req.Acks {
		ready := false
		if c != nil {
			if at, ok := c.at[id]; ok && !h.withhold && !h.now().Before(at) {
				ready = true
				delete(c.at, id) // delete on read, as Splunk does
				h.trueReads++
			}
		}
		out[strconv.FormatInt(id, 10)] = ready
	}
	hecAnswer(w, http.StatusOK, map[string]any{"acks": out})
}

// parseHECEvents reads concatenated HEC event objects.
func parseHECEvents(body []byte) ([]HECEvent, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	var out []HECEvent
	for {
		var e HECEvent
		err := dec.Decode(&e)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(e.Event) == 0 || e.Time == "" {
			return nil, errors.New("event or time missing")
		}
		var inner struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(e.Event, &inner)
		e.EventID = inner.EventID
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, errors.New("no data")
	}
	return out, nil
}

func hecAnswer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
