package notify

// The notification rule of a state that lasts (securitysignal.NotifyOnce): one
// notification for an open break, a reminder a day, and a new one when the
// break changes or comes back. It reads the ledger and the delivery rows that
// exist; it writes nothing, so a row read twice by the overlap is judged the
// same both times.

import (
	"context"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// signalDedupSQL and signalCountSQL read the dedup key and the summary count
// of a ledger row from its chained form (the ledger has no column for them).
const (
	signalDedupSQL = `(convert_from(s.canonical, 'UTF8')::jsonb #>> '{signal,dedup_key}')`
	signalCountSQL = `(convert_from(s.canonical, 'UTF8')::jsonb #>> '{signal,count}')`
	// signalAtSQL is the time of the signal (the start of the pass that found
	// the break), not the time it was recorded: the dispatcher reads rows in
	// the order they were recorded, and the moment of the break is the one that
	// says whether it goes on.
	signalAtSQL = `((convert_from(s.canonical, 'UTF8')::jsonb ->> 'time')::timestamptz)`

	// An earlier row of the same break within $4 seconds: the break goes on.
	breakContinuesSQL = `
SELECT EXISTS (
  SELECT 1 FROM elitea_runtime.security_signals s
   WHERE s.signal_type = $1 AND s.signal_type <> 'chain.epoch_link' AND s.id <> $2 AND ` + signalAtSQL + ` < $3
     AND ` + signalAtSQL + ` >= $3::timestamptz - make_interval(secs => $4::double precision)
     AND ` + signalDedupSQL + ` = $5 AND ` + signalCountSQL + ` IS NULL)`

	// A row of the same break that this recipient was notified of (not
	// suppressed) within $6 seconds.
	breakNotifiedSQL = `
SELECT EXISTS (
  SELECT 1 FROM elitea_runtime.security_signal_notification_deliveries d
    JOIN elitea_runtime.security_signals s ON s.event_id = d.signal_event_id
   WHERE d.route_id = $1 AND d.recipient_user_id = $2 AND d.state <> 'suppressed'
     AND s.signal_type = $3 AND s.id <> $4 AND ` + signalAtSQL + ` < $5
     AND ` + signalAtSQL + ` >= $5::timestamptz - make_interval(secs => $6::double precision)
     AND ` + signalDedupSQL + ` = $7 AND ` + signalCountSQL + ` IS NULL)`
)

// onceRule is the rule of one row, decided once for all its recipients.
type onceRule struct {
	rule      securitysignal.NotifyOnce
	continues bool
}

// onceRuleOf answers the rule that applies to row: skip is true for a row no
// recipient is told of (the summary of a window); otherwise rule is non-nil for
// a type with the rule and says whether the break goes on.
func (w *pageWriter) onceRuleOf(ctx context.Context, row committed) (rule *onceRule, skip bool, err error) {
	sig := row.canonical.Signal
	once, ok := securitysignal.NotifyOnceFor(sig.Type)
	if !ok {
		return nil, false, nil
	}
	if sig.Count > 0 {
		return nil, true, nil
	}
	if sig.DedupKey == "" {
		return nil, false, nil
	}
	var continues bool
	if err := w.tx.QueryRow(ctx, breakContinuesSQL, sig.Type, row.id, signalTime(row),
		(2 * once.Window).Seconds(), sig.DedupKey).Scan(&continues); err != nil {
		return nil, false, fmt.Errorf("read whether the break goes on: %w", err)
	}
	return &onceRule{rule: once, continues: continues}, false, nil
}

// repeats reports whether row is a repeat of an open break user was already
// told of within the reminder interval.
func (w *pageWriter) repeats(ctx context.Context, r *onceRule, route Route, user objectids.UserID, row committed) (bool, error) {
	if r == nil || !r.continues {
		return false, nil
	}
	var told bool
	if err := w.tx.QueryRow(ctx, breakNotifiedSQL, route.ID, user, row.canonical.Signal.Type, row.id, signalTime(row),
		(r.rule.After - time.Second).Seconds(), row.canonical.Signal.DedupKey).Scan(&told); err != nil {
		return false, fmt.Errorf("read whether the break was notified: %w", err)
	}
	return told, nil
}
