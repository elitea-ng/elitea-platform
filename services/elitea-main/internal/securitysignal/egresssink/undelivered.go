package egresssink

// platform.signal_dropped from the egress proxy's undelivered signals
// (ADR-0058 section 3, issue #3648; shared migration 0388).
//
// Each proxy process reports, per signal type, its cumulative count of
// refusal signals it could not deliver (EgressAuditService.
// ReportUndeliveredSignals). The Main replica that receives a report, in one
// transaction:
//   - upserts the row of the process and type: the count only moves up (a
//     late or retried report never lowers it); a new row starts its
//     observation at the count the proxy says Main last acknowledged, so a
//     row Main deleted as stale raises nothing twice;
//   - for each row whose count grew past its observation, stores one
//     platform.signal_dropped with the count since that observation as a
//     summary count, labelled with the dropped type and the producer; never
//     the process id (an internal pod name);
//   - writes the observation.
//
// The upsert locks the row, so two Main replicas serialise on it, and the
// event id is derived from the process, the type and the new cumulative
// count: another replica, a retried report or a restarted Main cannot raise
// the same observation twice (ingest is idempotent on the event id). A
// failed raise rolls the whole report back; the proxy reports again.
//
// The report never rides the signal queue it counts, so a full queue cannot
// drop it, and every type of the proxy has no table backstop: each raises.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/egresssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

var _ egresssignal.UndeliveredStore = (*Sink)(nil)

// UndeliveredStaleAfter is the age after which a fully observed row is
// deleted; a live proxy reports at least hourly.
const UndeliveredStaleAfter = 24 * time.Hour

// undeliveredNamespace is the uuid namespace of the derived event ids.
var undeliveredNamespace = uuid.MustParse("3a64e8b1-0058-4e3a-9c8d-3648d0e9a1f2")

// UndeliveredEventID is the event id of one observation.
func UndeliveredEventID(processID, signalType string, cumulative int64) string {
	return uuid.NewSHA1(undeliveredNamespace, fmt.Appendf(nil, "%s\x00%s\x00%d", processID, signalType, cumulative)).String()
}

// RecordUndelivered implements egresssignal.UndeliveredStore.
func (s *Sink) RecordUndelivered(ctx context.Context, report egresssignal.Undelivered) error {
	if !s.ingester.DigestKeyReady() {
		return egresssignal.ErrUnavailable
	}
	now := s.now().UTC()
	types := slices.Sorted(maps.Keys(report.Counts))
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var inputs []securitysignal.Input
		for _, t := range types {
			count := report.Counts[t]
			var observed int64
			// An existing row keeps its observation; the count never goes
			// down. RETURNING reads the row under the upsert's lock.
			if err := tx.QueryRow(ctx, `INSERT INTO elitea_runtime.egress_proxy_undelivered_signals
					(process_id, signal_type, undelivered_count, observed_count, updated_at)
				VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (process_id, signal_type) DO UPDATE SET
					undelivered_count = GREATEST(egress_proxy_undelivered_signals.undelivered_count, EXCLUDED.undelivered_count),
					updated_at = EXCLUDED.updated_at
				RETURNING undelivered_count, observed_count`,
				report.ProcessID, string(t), count, min(report.Acknowledged[t], count), now).Scan(&count, &observed); err != nil {
				return err
			}
			if count <= observed {
				continue
			}
			inputs = append(inputs, undeliveredInput(report.ProcessID, t, count, count-observed, now))
			if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.egress_proxy_undelivered_signals
				SET observed_count = $3 WHERE process_id = $1 AND signal_type = $2`,
				report.ProcessID, string(t), count); err != nil {
				return err
			}
		}
		if len(inputs) > 0 {
			results, err := s.ingester.IngestBatch(ctx, tx, inputs)
			if err != nil {
				return err
			}
			for _, r := range results {
				if r.Err != nil {
					// Not stored: roll the observation back, the proxy reports again.
					return r.Err
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("%w: %w", egresssignal.ErrUnavailable, err)
	}
	// The stale rows go in a statement of their own, after the commit, so
	// the report's row locks are never held across the scan of the table
	// (one row per proxy process and type). A failure leaves them to the
	// next report: they are fully observed, so they raise nothing.
	_ = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM elitea_runtime.egress_proxy_undelivered_signals
			WHERE updated_at < $1 AND observed_count = undelivered_count`, now.Add(-UndeliveredStaleAfter))
		return err
	})
	return nil
}

// undeliveredInput is the platform.signal_dropped of one observation: no
// content, no process id; the dropped type is the label.
func undeliveredInput(processID string, t refusalsignal.Type, cumulative, delta int64, at time.Time) securitysignal.Input {
	return securitysignal.Input{
		EventID:     UndeliveredEventID(processID, string(t), cumulative),
		Time:        at,
		Actor:       securitysignal.InputActor{Type: "system", ID: securitysignal.SignalProducerID},
		Type:        securitysignal.TypeSignalDropped,
		Disposition: securitysignal.DispositionObserved,
		Labels:      []string{string(t), "producer:" + securitysignal.EgressProxySourceService},
		Summary:     &securitysignal.Summary{Count: delta, FirstSeen: at, LastSeen: at},
	}
}
