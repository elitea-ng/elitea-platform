package auditexport

// The lag and backlog of each sink (issue 3634, for the Export tab of
// Security signals, E5.10): how far each of the sink's stream positions is
// behind the head of its stream, read at the moment of the sink read.
//
// One statement over the sink's positions, each compared with its stream's
// head; no event is scanned:
//
//   - backlog is the events waiting after the position. On the signal
//     stream (one position per chain partition) it is exact up to the
//     epoch links: the head's partition_seq minus the position's, summed
//     over the partitions (the links are counted, never exported, so it is
//     an upper bound by one per rotation). On admin_audit and run_steps it is
//     estimated from the ids: the head's id minus the id of the first row
//     after the position, plus one (ids a rolled-back transaction took are
//     counted). At least 1 whenever the position is behind. Both count only
//     what the relay may export now: a row of a transaction still running
//     (at or above the snapshot's xmin, the relays' bound) is not waiting,
//     and admin_audit rows from before export_txid are counted while the
//     position is still in that legacy phase.
//   - lag is the age of the oldest event not yet delivered: the time of the
//     first row after the position, in whole seconds; 0 at the head. One
//     index probe per position that is behind: on security_signal one
//     position per sink and partition.
//
// The read costs one probe per position, so a sink read keeps the answer
// for backlogTTL (backlogCache), and a read that fails or takes longer than
// backlogTimeout leaves the fields null rather than failing the sink read:
// they are advisory.
//
// The security audit outbox (security_audit) is not counted here: its rows
// are delivered by the outbox's own deliverer and its positions only sign
// checkpoints. A sink with no position on any counted stream (not yet served
// by a relay) has no lag and no backlog: the fields are null.

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// SinkStreamBacklog is a sink's lag and backlog on one stream.
type SinkStreamBacklog struct {
	Stream     string
	Backlog    int64
	LagSeconds int64
}

// sinkBacklogSQL reads, per sink and stream, the summed backlog and the
// largest lag of the positions ($1 the sink ids).
const sinkBacklogSQL = `
WITH bound AS (
    -- The relays' completeness bound (relay.go, selectRowsSQL): a row of a
    -- transaction still running is not yet exportable, so it is neither
    -- waiting nor the head.
    SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint AS xmin
), probe AS (
    SELECT p.sink_id, 'security_signal'::text AS stream,
           greatest(h.last_seq - p.last_id, 0) AS backlog,
           CASE WHEN h.last_seq > p.last_id THEN (
               SELECT s.recorded_at FROM elitea_runtime.security_signals AS s
                WHERE s.partition = p.partition_key
                  AND (s.epoch, s.partition_seq) > (p.last_txid, p.last_id)
                  AND s.signal_type <> '` + epochLinkType + `'
                ORDER BY s.epoch, s.partition_seq
                LIMIT 1) END AS oldest
      FROM elitea_runtime.audit_export_cursors AS p
      JOIN elitea_runtime.security_signal_heads AS h ON h.partition = p.partition_key
     WHERE p.stream = 'security_signal' AND p.partition_key <> '' AND p.sink_id = ANY($1::text[]::uuid[])
    UNION ALL
    SELECT p.sink_id, 'security_signal', 0, NULL
      FROM elitea_runtime.audit_export_cursors AS p
     WHERE p.stream = 'security_signal' AND p.partition_key = '' AND p.sink_id = ANY($1::text[]::uuid[])
    UNION ALL
    SELECT p.sink_id, 'admin_audit',
           CASE WHEN o.id IS NULL THEN 0 ELSE greatest(coalesce(h.id, o.id) - o.id + 1, 1) END,
           o.at
      FROM elitea_runtime.audit_export_cursors AS p
      CROSS JOIN bound AS b
      -- The head: the newest row the relay may export (a legacy row, or one
      -- whose transaction ended below the snapshot's xmin; selectRowsSQL).
      LEFT JOIN LATERAL (
          SELECT e.id FROM centry.audit_events AS e
           WHERE e.export_txid = 0 OR e.export_txid < b.xmin
           ORDER BY e.id DESC LIMIT 1) AS h ON true
      -- The first row the relay sends next: a legacy row after the id while
      -- the position is still in the legacy phase (txid 0), else the first
      -- exportable row after the position.
      LEFT JOIN LATERAL (
          SELECT x.id, x.at FROM (
              (SELECT 0 AS rank, e.id, e.timestamp AS at FROM centry.audit_events AS e
                WHERE p.last_txid = 0 AND e.export_txid = 0 AND e.id > p.last_id
                ORDER BY e.id LIMIT 1)
              UNION ALL
              (SELECT 1, e.id, e.timestamp FROM centry.audit_events AS e
                WHERE e.export_txid <> 0 AND e.export_txid < b.xmin
                  AND (e.export_txid, e.id) > (p.last_txid, p.last_id)
                ORDER BY e.export_txid, e.id LIMIT 1)) AS x
           ORDER BY x.rank LIMIT 1) AS o ON true
     WHERE p.stream = 'admin_audit' AND p.partition_key = '' AND p.sink_id = ANY($1::text[]::uuid[])
    UNION ALL
    SELECT p.sink_id, 'run_steps',
           CASE WHEN o.id IS NULL THEN 0 ELSE greatest(coalesce(h.id, o.id) - o.id + 1, 1) END,
           o.at
      FROM elitea_runtime.audit_export_cursors AS p
      CROSS JOIN bound AS b
      LEFT JOIN LATERAL (
          SELECT s.id FROM elitea_runtime.run_steps AS s
           WHERE s.export_txid < b.xmin
           ORDER BY s.id DESC LIMIT 1) AS h ON true
      LEFT JOIN LATERAL (
          SELECT s.id, s.recorded_at AS at FROM elitea_runtime.run_steps AS s
           WHERE s.export_txid < b.xmin AND (s.export_txid, s.id) > (p.last_txid, p.last_id)
           ORDER BY s.export_txid, s.id LIMIT 1) AS o ON true
     WHERE p.stream = 'run_steps' AND p.partition_key = '' AND p.sink_id = ANY($1::text[]::uuid[])
)
SELECT sink_id::text, stream, sum(backlog)::bigint,
       coalesce(max(greatest(floor(extract(epoch FROM clock_timestamp() - oldest)), 0)), 0)::bigint
  FROM probe
 GROUP BY sink_id, stream
 ORDER BY sink_id, stream`

// readSinkBacklogs reads the lag and backlog of each sink, by sink id. A
// sink with no position is absent.
func readSinkBacklogs(ctx context.Context, db RowsQuerier, sinkIDs []string) (map[string][]SinkStreamBacklog, error) {
	out := map[string][]SinkStreamBacklog{}
	if len(sinkIDs) == 0 {
		return out, nil
	}
	rows, err := db.Query(ctx, sinkBacklogSQL, sinkIDs)
	if err != nil {
		return nil, fmt.Errorf("read the export sink backlogs: %w", err)
	}
	type row struct {
		sink string
		SinkStreamBacklog
	}
	read, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var v row
		return v, r.Scan(&v.sink, &v.Stream, &v.Backlog, &v.LagSeconds)
	})
	if err != nil {
		return nil, fmt.Errorf("read the export sink backlogs: %w", err)
	}
	for _, r := range read {
		out[r.sink] = append(out[r.sink], r.SinkStreamBacklog)
	}
	return out, nil
}

// withBacklog sets a sink view's lag and backlog from its streams: the
// backlog summed, the lag the largest; both nil with no position.
func withBacklog(view AdminSink, streams []SinkStreamBacklog) AdminSink {
	view.BacklogStreams = nil
	view.Backlog, view.LagSeconds = nil, nil
	if len(streams) == 0 {
		return view
	}
	var backlog, lag int64
	for _, s := range streams {
		backlog += s.Backlog
		lag = max(lag, s.LagSeconds)
	}
	view.BacklogStreams = slices.Clone(streams)
	view.Backlog, view.LagSeconds = &backlog, &lag
	return view
}

// backlogTTL is how long a sink read reuses the lag and backlog it read;
// backlogTimeout bounds the read.
const (
	backlogTTL     = 5 * time.Second
	backlogTimeout = 2 * time.Second
)

// backlogCache keeps the lag and backlog of each sink for backlogTTL.
type backlogCache struct {
	mu   sync.Mutex
	now  func() time.Time
	byID map[string]backlogEntry
}

type backlogEntry struct {
	at      time.Time
	streams []SinkStreamBacklog
}

func newBacklogCache(now func() time.Time) *backlogCache {
	if now == nil {
		now = time.Now
	}
	return &backlogCache{now: now, byID: map[string]backlogEntry{}}
}

// sinkBacklogs answers the lag and backlog of each sink: from the cache
// while fresh, else one read of the sinks it lacks. A failed or slow read is
// logged and answers no entry for those sinks (null fields), never an error.
func sinkBacklogs(ctx context.Context, db RowsQuerier, cache *backlogCache, sinkIDs []string) map[string][]SinkStreamBacklog {
	out := map[string][]SinkStreamBacklog{}
	missing := sinkIDs
	if cache != nil {
		missing = nil
		cache.mu.Lock()
		now := cache.now()
		for _, id := range sinkIDs {
			if e, ok := cache.byID[id]; ok && now.Sub(e.at) < backlogTTL {
				if len(e.streams) > 0 {
					out[id] = e.streams
				}
				continue
			}
			missing = append(missing, id)
		}
		cache.mu.Unlock()
	}
	if len(missing) == 0 {
		return out
	}
	readCtx, cancel := context.WithTimeout(ctx, backlogTimeout)
	defer cancel()
	read, err := readSinkBacklogs(readCtx, db, missing)
	if err != nil {
		slog.WarnContext(ctx, "export sink lag and backlog not read; the sinks are listed without them", "sinks", len(missing), "error", err)
		return out
	}
	if cache != nil {
		cache.mu.Lock()
		now := cache.now()
		for _, id := range missing {
			cache.byID[id] = backlogEntry{at: now, streams: read[id]}
		}
		// Forget the entries of sinks no read asked for since long ago.
		for id, e := range cache.byID {
			if now.Sub(e.at) > 10*backlogTTL {
				delete(cache.byID, id)
			}
		}
		cache.mu.Unlock()
	}
	for _, id := range missing {
		if len(read[id]) > 0 {
			out[id] = read[id]
		}
	}
	return out
}
