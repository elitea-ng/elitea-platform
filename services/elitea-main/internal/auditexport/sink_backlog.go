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
//     counted). At least 1 whenever the position is behind.
//   - lag is the age of the oldest event not yet delivered: the time of the
//     first row after the position (one index probe per position), in whole
//     seconds; 0 at the head.
//
// The security audit outbox (security_audit) is not counted here: its rows
// are delivered by the outbox's own deliverer and its positions only sign
// checkpoints. A sink with no position on any counted stream (not yet served
// by a relay) has no lag and no backlog: the fields are null.

import (
	"context"
	"fmt"
	"slices"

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
WITH probe AS (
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
     WHERE p.stream = 'security_signal' AND p.partition_key <> '' AND p.sink_id::text = ANY($1::text[])
    UNION ALL
    SELECT p.sink_id, 'security_signal', 0, NULL
      FROM elitea_runtime.audit_export_cursors AS p
     WHERE p.stream = 'security_signal' AND p.partition_key = '' AND p.sink_id::text = ANY($1::text[])
    UNION ALL
    SELECT p.sink_id, 'admin_audit',
           CASE WHEN o.id IS NULL THEN 0 ELSE greatest(h.id - o.id + 1, 1) END,
           o.at
      FROM elitea_runtime.audit_export_cursors AS p
      LEFT JOIN LATERAL (
          SELECT e.id FROM centry.audit_events AS e WHERE e.export_txid <> 0
           ORDER BY e.export_txid DESC, e.id DESC LIMIT 1) AS h ON true
      LEFT JOIN LATERAL (
          SELECT e.id, e.timestamp AS at FROM centry.audit_events AS e
           WHERE e.export_txid <> 0 AND (e.export_txid, e.id) > (p.last_txid, p.last_id)
           ORDER BY e.export_txid, e.id LIMIT 1) AS o ON true
     WHERE p.stream = 'admin_audit' AND p.partition_key = '' AND p.sink_id::text = ANY($1::text[])
    UNION ALL
    SELECT p.sink_id, 'run_steps',
           CASE WHEN o.id IS NULL THEN 0 ELSE greatest(h.id - o.id + 1, 1) END,
           o.at
      FROM elitea_runtime.audit_export_cursors AS p
      LEFT JOIN LATERAL (
          SELECT s.id FROM elitea_runtime.run_steps AS s
           ORDER BY s.export_txid DESC, s.id DESC LIMIT 1) AS h ON true
      LEFT JOIN LATERAL (
          SELECT s.id, s.recorded_at AS at FROM elitea_runtime.run_steps AS s
           WHERE (s.export_txid, s.id) > (p.last_txid, p.last_id)
           ORDER BY s.export_txid, s.id LIMIT 1) AS o ON true
     WHERE p.stream = 'run_steps' AND p.partition_key = '' AND p.sink_id::text = ANY($1::text[])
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
