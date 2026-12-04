package securitysignal

// platform.signal_dropped for the gateway signals that have no table
// backstop (ADR-0058 section 4, story E1.10c, issue 2651).
//
// Three kinds of gateway signal have no row a reconcile routine could
// rebuild them from: content.provider_refusal, the edge identity refusals
// (access.authn_failed) and the gateway's egress refusals
// (egress.host_refused). When the gateway cannot publish one of them, the
// loss must not be silent. Each gateway replica writes its cumulative count
// of signals never published, per type, to
// gateway.security_signal_publish_failures (shared migration 0307; the
// gateway's signalpub.FailureFlusher, every 15 seconds). This routine reads
// that table and raises the signal.
//
// The ADR says Main raises the signal "from that counter". The gateway's
// counter lives per replica in memory and on /metrics, and Main's only
// channel to the gateway (GatewayService.GovernanceStatus) reaches one random
// pod of a Service, so it cannot sum per replica. The table keyed by replica
// sums correctly and survives a restart of Main: a deliberate reading of the
// ADR's wording, recorded in issue 2651.
//
// One poll, in one transaction:
//   - only one Main replica polls at a time: pg_try_advisory_xact_lock; a
//     replica that does not get it does nothing this round;
//   - for each row of the three types whose count grew since the last
//     observation (observed_count, written back in the same transaction),
//     one platform.signal_dropped with the count since that observation as
//     a summary count, labelled with the dropped type; never the replica id
//     (an internal pod name);
//   - a count lower than the observation means the replica id was reused by
//     a restarted process: a new episode starts (episode + 1) and the whole
//     count is new;
//   - the event id is derived from the replica, the type, the episode and
//     the new cumulative count, so a second Main replica, a retried
//     transaction or a restart cannot raise the same observation twice
//     (ingest is idempotent on the event id);
//   - rows of the other types (they have a table backstop and are only
//     delayed, E1.9a) are observed and raise nothing;
//   - rows not written for a day (a replica that is gone; a live one writes
//     at least hourly) are deleted, only once fully observed. A live replica
//     that could not write for a day creates its row again starting from
//     the count of its last successful write, which Main had observed in
//     full, so nothing is raised twice.
//
// A raise is a summary signal, which ingest never coalesces: during a
// sustained outage each poll that sees a count grow raises one signal per
// type per gateway replica (about two a minute per type and replica at the
// default poll interval), each with its own count.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// GatewayNoBackstopTypes are the gateway signal types whose failed publish
// raises platform.signal_dropped (ADR-0058 section 4, the backstop table).
var GatewayNoBackstopTypes = []string{"content.provider_refusal", "access.authn_failed", "egress.host_refused"}

// DefaultGatewayDropPollInterval is how often Main reads the table.
const DefaultGatewayDropPollInterval = 30 * time.Second

// GatewayDropStaleAfter is the age after which a replica's row is deleted.
const GatewayDropStaleAfter = 24 * time.Hour

// gatewayDropLockKey is the advisory lock of one poll ("E1.10c").
const gatewayDropLockKey int64 = 0x0058_e110c

// gatewayDropNamespace is the uuid namespace of the derived event ids.
var gatewayDropNamespace = uuid.MustParse("6b3c2f0e-58e1-4c10-9a5c-2651d0d0e1aa")

// gatewayDropEventID is the event id of one observation.
func gatewayDropEventID(replica, signalType string, episode int, cumulative int64) string {
	return uuid.NewSHA1(gatewayDropNamespace, fmt.Appendf(nil, "%s\x00%s\x00%d\x00%d", replica, signalType, episode, cumulative)).String()
}

// GatewayDropPoll is the result of one poll.
type GatewayDropPoll struct {
	// Ran is false when another replica held the lock.
	Ran bool
	// Raised is the number of platform.signal_dropped stored.
	Raised int
	// Deleted is the number of stale rows deleted.
	Deleted int64
}

type gatewayFailureRow struct {
	replica, signalType string
	failed, observed    int64
	episode             int
	updated             time.Time
}

// PollGatewayPublishFailures runs one poll in its own transaction on db.
// now is the poll's clock (the stale bound).
func (i *Ingester) PollGatewayPublishFailures(ctx context.Context, db TxBeginner, now time.Time) (GatewayDropPoll, error) {
	var out GatewayDropPoll
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		out = GatewayDropPoll{}
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, gatewayDropLockKey).Scan(&out.Ran); err != nil {
			return err
		}
		if !out.Ran {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT replica_id, signal_type, failed_count, observed_count, episode, updated_at
			FROM gateway.security_signal_publish_failures ORDER BY replica_id, signal_type FOR UPDATE`)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (gatewayFailureRow, error) {
			var g gatewayFailureRow
			err := r.Scan(&g.replica, &g.signalType, &g.failed, &g.observed, &g.episode, &g.updated)
			return g, err
		})
		if err != nil {
			return err
		}
		for _, g := range list {
			delta, episode := g.failed-g.observed, g.episode
			if g.failed < g.observed {
				// The replica id was reused by a restarted process.
				delta, episode = g.failed, g.episode+1
			}
			if delta == 0 && episode == g.episode {
				continue
			}
			if delta > 0 && slices.Contains(GatewayNoBackstopTypes, g.signalType) {
				if _, err := i.Ingest(ctx, tx, gatewayDroppedInput(g, episode, delta)); err != nil {
					return fmt.Errorf("raise platform.signal_dropped for %s: %w", g.signalType, err)
				}
				out.Raised++
			}
			if _, err := tx.Exec(ctx, `UPDATE gateway.security_signal_publish_failures
				SET observed_count = $3, episode = $4 WHERE replica_id = $1 AND signal_type = $2`,
				g.replica, g.signalType, g.failed, episode); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM gateway.security_signal_publish_failures
			WHERE updated_at < $1 AND observed_count = failed_count`, now.Add(-GatewayDropStaleAfter))
		if err != nil {
			return err
		}
		out.Deleted = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return GatewayDropPoll{}, err
	}
	return out, nil
}

// gatewayDroppedInput is the platform.signal_dropped of one observation: no
// content, no replica id; the dropped type is the label.
func gatewayDroppedInput(g gatewayFailureRow, episode int, delta int64) Input {
	return Input{
		EventID:     gatewayDropEventID(g.replica, g.signalType, episode, g.failed),
		Time:        g.updated,
		Actor:       InputActor{Type: "system", ID: SignalProducerID},
		Type:        TypeSignalDropped,
		Disposition: DispositionObserved,
		Labels:      []string{g.signalType},
		Summary:     &Summary{Count: delta, FirstSeen: g.updated, LastSeen: g.updated},
	}
}
