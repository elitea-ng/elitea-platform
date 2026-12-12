package auditexport

// The indexer acknowledgement of a splunk_hec sink with ack: required
// (ADR-0058 decision 6 "Delivery, per sink type", E4.7, issue 2394).
//
// Each batch is sent on a fresh channel id (header X-Splunk-Request-Channel);
// every POST of the batch answers an ackId. The sink then polls
// POST …/services/collector/ack?channel=<id> with {"acks":[ids]} at a
// bounded interval (1 second, backing off to 5) until every id is true, the
// Send's context ends, or the acknowledgement timeout passes. Only then does
// Send report the batch settled, and the relay's compare-and-set moves the
// position.
//
// Splunk keeps a status in indexer memory and deletes it once a client has
// read true. The in-flight state (channel, ack ids, the ids already read
// true, the sent time, and which events it covers) is therefore persisted on
// the cursor row (elitea_runtime.audit_export_cursors.ack_state, shared
// 0385) through an ackSlot the table relay puts in the Send's context: a
// relay that stops, on any replica, resumes polling from it; a relay that
// stopped between the read of true and the commit finds the status gone,
// waits for the timeout, and sends the same events again on a NEW channel.
// The guarantee is at least once to the indexer tier, with duplicates after
// a resend (the receiver deduplicates on event_id). An acknowledgement says
// the batch was replicated, not that it is searchable.
//
// No database transaction is held across a poll: each save is one
// statement, guarded by the position it was read at. A Send with no slot
// (the security audit outbox, a checkpoint, a test event) keeps the state
// in memory for that Send only; their callers treat ErrAwaitingAck as a
// hold (retried at the next pass), not as a failure.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// HeaderSplunkChannel carries the HEC channel id of a batch sent with
// ack: required.
const HeaderSplunkChannel = "X-Splunk-Request-Channel"

// The poll interval of the acknowledgement endpoint: 1 second, backing off
// by a second per poll to 5.
const (
	hecFirstPoll = time.Second
	hecMaxPoll   = 5 * time.Second
)

// ErrAwaitingAck reports that the batch, or its rest after a settled
// prefix, is held: it was sent and its acknowledgement is not seen yet, or
// it was not sent because an earlier batch is still held. It is not a
// failure: the relay counts nothing as failed and serves the position again
// at its next pass.
var ErrAwaitingAck = errors.New("the batch waits for the Splunk indexer acknowledgement")

// errHeldByOtherBatch is ErrAwaitingAck for a batch that was not sent: an
// earlier batch of the sink waits for its acknowledgement.
var errHeldByOtherBatch = fmt.Errorf("%w: an earlier batch of the sink is in flight, nothing else was sent", ErrAwaitingAck)

// IsAwaitingAck reports whether err is a hold for the indexer
// acknowledgement: not a failure, the events wait for the next pass.
func IsAwaitingAck(err error) bool { return errors.Is(err, ErrAwaitingAck) }

// errHECAckDisabled: the token has no indexer acknowledgement (HEC code 14,
// or no ackId in a 2xx answer). A configuration error: the events wait. It
// is not retried within the Send, and the sink sends nothing more for its
// ack_timeout (hecAckDisabledHold): a 2xx without an ackId means Splunk
// indexed the events, so every try would index them again.
var errHECAckDisabled = errors.New("the HEC token does not have indexer acknowledgement enabled; enable it on the token (Splunk Enterprise) or set options.ack to off (Splunk Cloud Platform)")

// hecAckState is the persisted in-flight state of one batch. It never holds
// a secret.
type hecAckState struct {
	Channel string  `json:"channel"`
	AckIDs  []int64 `json:"ack_ids"`
	// Acked are the ids already read true. Splunk deleted their status.
	Acked  []int64   `json:"acked,omitempty"`
	SentAt time.Time `json:"sent_at"`
	// Count and Key say which events the state covers: the first Count
	// events of the batch read at the position, batchKey of them (their
	// event ids and delivery_seq values).
	Count    int    `json:"count"`
	Key      string `json:"key"`
	FirstSeq *int64 `json:"first_delivery_seq,omitempty"`
	LastSeq  *int64 `json:"last_delivery_seq,omitempty"`
	// Sends is how many channels the events were sent on.
	Sends int `json:"sends"`
}

func (s *hecAckState) pending() []int64 {
	out := make([]int64, 0, len(s.AckIDs))
	for _, id := range s.AckIDs {
		if !slices.Contains(s.Acked, id) {
			out = append(out, id)
		}
	}
	return out
}

// covers reports whether the state is of the first Count events of events.
func (s *hecAckState) covers(events []Event) bool {
	return s.Count > 0 && s.Count <= len(events) && batchKey(events[:s.Count]) == s.Key
}

// ackSlot is the persisted acknowledgement state of the position a table
// relay is sending from.
type ackSlot struct {
	// state is the stored ack_state (nil: none).
	state []byte
	// others reads when the newest batch another position of the sink holds
	// was sent (zero: none). While such a batch is within the sink's
	// ack_timeout no new batch may be sent from this one: the positions
	// share the sink's delivery_seq counter. A state past the timeout holds
	// nothing: its position sends it again with the values it took (and
	// re-stamps them if the counter moved), and a position no relay serves
	// any more (a stream turned off, a sink whose ack mode changed) cannot
	// stall the sink. It is read only by an ack: required send.
	others func(ctx context.Context) (time.Time, error)
	// save stores a state, or clears it with nil.
	save func(ctx context.Context, state []byte) error
}

// heldByOthers reports whether another position holds a batch sent less
// than timeout before now. A failed read holds.
func (s *ackSlot) heldByOthers(ctx context.Context, now time.Time, timeout time.Duration) bool {
	if s.others == nil {
		return false
	}
	sentAt, err := s.others(ctx)
	if err != nil {
		return true
	}
	return !sentAt.IsZero() && now.Sub(sentAt) < timeout
}

type ackSlotKey struct{}

// withAckSlot gives a Send the persisted state of its position.
func withAckSlot(ctx context.Context, slot *ackSlot) context.Context {
	return context.WithValue(ctx, ackSlotKey{}, slot)
}

// ackSlotOf is the Send's slot, or one in memory for this Send only.
func ackSlotOf(ctx context.Context) *ackSlot {
	if slot, ok := ctx.Value(ackSlotKey{}).(*ackSlot); ok && slot != nil {
		return slot
	}
	return &ackSlot{save: func(context.Context, []byte) error { return nil }}
}

// ackStatesSentAtSQL is when the newest HEC acknowledgement state of the
// sink was sent ($1 sink id; NULL: none). The relay's own read
// (ackHeldElsewhereSQL) leaves out the position it serves.
const ackStatesSentAtSQL = `
SELECT max((ack_state->>'sent_at')::timestamptz)
  FROM elitea_runtime.audit_export_cursors
 WHERE sink_id = $1::uuid AND ack_state IS NOT NULL`

// withSinkAckHold gives a Send that takes delivery_seq values from the
// sink's counter outside a table position (a checkpoint, the security audit
// outbox, a test event) a slot in memory that holds it while a position of
// the sink has a batch in flight: those values are the in-flight batch's
// until it is recorded. The database is read only if the sink is a
// splunk_hec sink with ack: required, the one Send that asks.
func withSinkAckHold(ctx context.Context, db RowQuerier, sinkID string) context.Context {
	return withAckSlot(ctx, &ackSlot{
		others: func(ctx context.Context) (time.Time, error) {
			var sentAt *time.Time
			if err := db.QueryRow(ctx, ackStatesSentAtSQL, sinkID).Scan(&sentAt); err != nil {
				return time.Time{}, err
			}
			if sentAt == nil {
				return time.Time{}, nil
			}
			return *sentAt, nil
		},
		save: func(context.Context, []byte) error { return nil },
	})
}

func (s *ackSlot) load() *hecAckState {
	if len(s.state) == 0 {
		return nil
	}
	var st hecAckState
	if json.Unmarshal(s.state, &st) != nil || st.Channel == "" || len(st.AckIDs) == 0 {
		return nil // unreadable: the batch is sent again
	}
	return &st
}

func (s *ackSlot) store(ctx context.Context, st *hecAckState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// The save outlives a Send whose context just ended: the state is what
	// lets the next pass resume.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.save(saveCtx, raw); err != nil {
		return fmt.Errorf("record the HEC acknowledgement state: %w", err)
	}
	s.state = raw
	return nil
}

// hecSend collects the ack ids of the POSTs of one batch. It travels in
// the context of the send, so the shared send path (parts, bisection,
// retries) is the same with and without the acknowledgement.
type hecSend struct {
	channel string
	ackIDs  []int64
}

type hecSendKey struct{}

func hecSendOf(ctx context.Context) *hecSend {
	hs, _ := ctx.Value(hecSendKey{}).(*hecSend)
	return hs
}

// holdAckDisabled stops the sink's ack: required sends for its
// ack_timeout: the token has no indexer acknowledgement.
func (w *WebhookSink) holdAckDisabled() {
	until := w.cfg.Now().Add(w.hec.AckTimeout)
	w.mu.Lock()
	w.ackDisabledUntil = until
	w.mu.Unlock()
	w.logger().Error("auditexport: the Splunk HEC token does not have indexer acknowledgement enabled; the sink sends nothing until the ack_timeout passes. Enable it on the token or set options.ack to off",
		"sink", w.Name(), "until", until)
}

// ackDisabled reports whether the sink is held by holdAckDisabled.
func (w *WebhookSink) ackDisabled() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfg.Now().Before(w.ackDisabledUntil)
}

// sendAcked is Send with ack: required.
func (w *WebhookSink) sendAcked(ctx context.Context, events []Event) error {
	if w.ackDisabled() {
		return errHECAckDisabled
	}
	slot := ackSlotOf(ctx)
	total := len(events)
	sends := 0
	if st := slot.load(); st != nil {
		if st.covers(events) {
			if w.cfg.Now().Sub(st.SentAt) < w.hec.AckTimeout {
				return w.awaitAcks(ctx, slot, st, total, nil)
			}
			// The bound passed: the same events, in the same order, on a
			// new channel (a status read true before a stop is gone).
			w.logger().Warn("auditexport: no Splunk indexer acknowledgement within the bound; sending the batch again on a new channel",
				"sink", w.Name(), "events", st.Count, "sent_at", st.SentAt, "ack_timeout", w.hec.AckTimeout.String())
			events, sends = events[:st.Count], st.Sends
		}
		// Otherwise the batch at the position changed: a filter, or a
		// re-stamp after a lost counter race (the key holds the
		// delivery_seq values, which the receiver must hold as the relay
		// records them). What is there now is sent; the old channel's
		// acknowledgements are abandoned.
		if !st.covers(events) {
			w.logger().Warn("auditexport: the batch at the position is not the one waiting for its Splunk indexer acknowledgement; sending what is there now on a new channel",
				"sink", w.Name(), "events", len(events), "was", st.Count)
		}
	}
	if sends == 0 && slot.heldByOthers(ctx, w.cfg.Now(), w.hec.AckTimeout) {
		return errHeldByOtherBatch
	}
	hs := &hecSend{channel: uuid.NewString()}
	sent, sendErr := w.sendAll(context.WithValue(ctx, hecSendKey{}, hs), events)
	if sent == 0 {
		return sendErr
	}
	st := &hecAckState{
		Channel: hs.channel, AckIDs: hs.ackIDs, SentAt: w.cfg.Now().UTC(),
		Count: sent, Key: batchKey(events[:sent]), Sends: sends + 1,
		FirstSeq: events[0].DeliverySeq, LastSeq: events[sent-1].DeliverySeq,
	}
	if err := slot.store(ctx, st); err != nil {
		// Without the state a stop would lose the ack ids: report nothing
		// settled, and the next pass sends again.
		return errors.Join(sendErr, err)
	}
	return w.awaitAcks(ctx, slot, st, total, sendErr)
}

// awaitAcks polls until every ack id of st was read true, then reports the
// events st covers settled (of total offered). sendErr is the failure that
// ended the send after st.Count events, reported after them.
func (w *WebhookSink) awaitAcks(ctx context.Context, slot *ackSlot, st *hecAckState, total int, sendErr error) error {
	for wait := hecFirstPoll; ; wait = min(wait+time.Second, hecMaxPoll) {
		done, err := w.pollAcks(ctx, slot, st)
		if err != nil {
			return err
		}
		if done {
			if st.Count == total && sendErr == nil {
				return nil
			}
			if sendErr == nil {
				sendErr = ErrAwaitingAck
			}
			return &PartialError{Settled: st.Count, Err: sendErr}
		}
		if w.cfg.Now().Sub(st.SentAt) >= w.hec.AckTimeout {
			return ErrAwaitingAck // the next pass sends again
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return ErrAwaitingAck
		}
		if err := w.cfg.Sleep(ctx, wait); err != nil {
			return ErrAwaitingAck
		}
	}
}

// pollAcks asks for the pending ack ids once. Ids read true are saved, so a
// later pass does not wait for a status Splunk already deleted.
func (w *WebhookSink) pollAcks(ctx context.Context, slot *ackSlot, st *hecAckState) (bool, error) {
	pending := st.pending()
	if len(pending) == 0 {
		return true, nil
	}
	body, err := json.Marshal(map[string][]int64{"acks": pending})
	if err != nil {
		return false, err
	}
	u, err := url.Parse(w.ackURL)
	if err != nil {
		return false, fmt.Errorf("build the HEC acknowledgement request: %w", err)
	}
	q := u.Query()
	q.Set("channel", st.Channel)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("build the HEC acknowledgement request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", w.cfg.UserAgent)
	req.Header.Set(HeaderSplunkChannel, st.Channel)
	before := req.Header.Clone()
	for _, a := range w.cfg.Authenticators {
		if err := a.Apply(ctx, req); err != nil {
			return false, scrubHeaderValues(err, setValues(before, req.Header))
		}
	}
	credentials := setValues(before, req.Header)
	resp, err := w.cfg.Client.Do(req)
	if err != nil {
		return false, scrubHeaderValues(fmt.Errorf("poll the HEC acknowledgement: %w", err), credentials)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusBadRequest && hecCode(answer) == 14 {
			return false, errHECAckDisabled
		}
		// A refused token (401, 403) pauses the sink like a refused send
		// (E4.16): the error carries the status.
		return false, fmt.Errorf("the HEC acknowledgement endpoint: %w", &ReceiverStatusError{Status: resp.StatusCode})
	}
	var parsed struct {
		Acks map[string]bool `json:"acks"`
	}
	if err := json.Unmarshal(answer, &parsed); err != nil {
		return false, errors.New("the HEC acknowledgement answer is not the expected JSON object")
	}
	read := false
	for _, id := range pending {
		if parsed.Acks[strconv.FormatInt(id, 10)] {
			st.Acked = append(st.Acked, id)
			read = true
		}
	}
	if len(st.pending()) == 0 {
		return true, nil // the record that moves the position clears the state
	}
	if read {
		if err := slot.store(ctx, st); err != nil {
			w.logger().Debug("auditexport: the HEC acknowledgement state was not saved; a stop now waits for the bound", "sink", w.Name(), "err", err)
		}
	}
	return false, nil
}

// hecCode is the "code" of a HEC answer, or -1.
func hecCode(body []byte) int {
	var answer struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Code == nil {
		return -1
	}
	return *answer.Code
}

// hecAckID reads the ackId of an event endpoint answer.
func hecAckID(body []byte) (int64, bool) {
	var answer struct {
		AckID *int64 `json:"ackId"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.AckID == nil {
		return 0, false
	}
	return *answer.AckID, true
}
