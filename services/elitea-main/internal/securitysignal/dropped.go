package securitysignal

// Signals lost while the deployment key is missing (ADR-0058 "Key
// bootstrap", story E0.14a, issue #2560).
//
// A missing key never stops a service: the signal is refused and counted
// with the reason key_missing. While signals are being lost for that reason,
// platform.signal_dropped is raised once per episode (the issue's rule), at
// the first timer tick after the first drop, with the count of the signals
// lost up to that raise. Drops after the raise in the same episode are not
// raised again: the ingest counter (reason key_missing) carries the running
// total, and the posture names the key for as long as it is missing. An
// episode starts at the first drop and ends when the key is usable again;
// the next drop after that starts a new episode.
//
// With the production key source (keys.Set) a deployment key, once read,
// never becomes missing again in the same process (a failed read keeps the
// last good key), so an episode cannot end and restart between two ticks
// unseen; a source that can flap closes the episode on any ingest or tick
// that finds the key usable.
//
// Without the key a signal cannot get a keyed dedup_key. The ADR is silent
// on this case; the decision for #2560 (recorded as an ADR gap) is that the
// raise of platform.signal_dropped alone falls back to an unkeyed marker,
// "nokey:" and the hex SHA-256 of its type and reason. That signal has no
// subject, no content and no client key, so the marker holds nothing
// personal; every other signal is dropped.
//
// The episode lives in the memory of one replica: each replica raises its
// own, and a restart starts afresh (the counter keeps the totals); the
// server raises a pending episode once more on shutdown. Raises share the
// marker but never fold into each other: a raise is a summary signal, which
// is never coalesced, and each has its own event id.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TypeSignalDropped is the registry type raised for lost signals.
const TypeSignalDropped = "platform.signal_dropped"

// ReasonKeyMissing is the refusal reason of a signal ingested while the
// deployment key is missing or invalid, on the ingest counter and on the
// raised platform.signal_dropped (its label).
const ReasonKeyMissing = "key_missing"

// FallbackKeyID is the prefix of the unkeyed marker. No deployment key may
// carry this id (ValidateDigestKeys), so the marker never passes for a value
// made with a key.
const FallbackKeyID = "nokey"

// fallbackLabel is the domain label of the unkeyed marker.
const fallbackLabel = "elitea.security_signal.nokey.v1"

// fallbackDedupKey is the unkeyed dedup marker of a dropped episode's raise:
// "nokey:<hex SHA-256 of the type and the reason>".
func fallbackDedupKey(signalType, reason string) string {
	h := sha256.New()
	writeField(h, fallbackLabel)
	writeField(h, signalType)
	writeField(h, reason)
	return FallbackKeyID + ":" + hex.EncodeToString(h.Sum(nil))
}

// SignalProducerID is the actor id of a signal Main raises about itself.
const SignalProducerID = "elitea-main"

// lostEpisode counts the signals dropped for a missing key.
type lostEpisode struct {
	mu          sync.Mutex
	count       int64
	first, last time.Time
	// raised: this episode's signal is stored; closed: the key was usable
	// again after the episode's last drop.
	raised, closed bool
}

type lostSnapshot struct {
	count       int64
	first, last time.Time
}

// record counts one drop. A drop after a raised and closed episode starts a
// new one; a drop after a closed episode that was never raised joins it, so
// no loss goes unreported.
func (e *lostEpisode) record(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.count == 0 || (e.raised && e.closed) {
		e.count, e.first, e.raised = 0, now, false
	}
	e.closed = false
	e.count++
	e.last = now
}

// keyBack closes the open episode: the key is usable.
func (e *lostEpisode) keyBack() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.count > 0 {
		e.closed = true
	}
}

// pending is the episode to raise, if any.
func (e *lostEpisode) pending() (lostSnapshot, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.count == 0 || e.raised {
		return lostSnapshot{}, false
	}
	return lostSnapshot{count: e.count, first: e.first, last: e.last}, true
}

// markRaised records that the open episode is stored. Drops counted after
// the snapshot (including those between the snapshot and the commit) stay
// in the same, now raised, episode and are not raised again.
func (e *lostEpisode) markRaised() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.count > 0 {
		e.raised = true
	}
}

// TxBeginner opens a transaction: a pool or a connection.
type TxBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// RaiseDroppedSignals stores the platform.signal_dropped of the current
// episode of signals lost for a missing deployment key, once per episode,
// in its own transaction on db. It reports whether it stored one. With the
// key still missing the signal gets the unkeyed marker as its dedup_key.
// Main calls it on a timer (cmd/elitea-main); a failure leaves the episode
// to the next call.
func (i *Ingester) RaiseDroppedSignals(ctx context.Context, db TxBeginner) (bool, error) {
	if _, err := currentDigestKey(i.keys); err == nil {
		i.lost.keyBack()
	}
	snap, ok := i.lost.pending()
	if !ok {
		return false, nil
	}
	in := Input{
		EventID: uuid.NewString(), Time: snap.last,
		Actor:       InputActor{Type: "system", ID: SignalProducerID},
		Type:        TypeSignalDropped,
		Disposition: DispositionObserved,
		Labels:      []string{ReasonKeyMissing},
		Summary:     &Summary{Count: snap.count, FirstSeen: snap.first, LastSeen: snap.last},
		fallback:    ReasonKeyMissing,
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, err := i.Ingest(ctx, tx, in)
		return err
	}); err != nil {
		return false, err
	}
	i.lost.markRaised()
	return true, nil
}
