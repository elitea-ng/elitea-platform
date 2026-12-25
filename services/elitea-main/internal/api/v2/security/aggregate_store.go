package security

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The aggregate queries. Every filter is a bound parameter and no
// identifier is built from input (the style of eliteacore/audit_query.go).
// Each reads the same range of the ledger: $1 the partitions as GUID text (none:
// every partition, the platform's included), $2 and $3 the time range. Epoch link
// rows are chain records, never signals. No query joins the surrogate
// table: the answer is counts.
//
// The scan uses the ledger's indexes on (project_id, occurred_at) and
// (severity, occurred_at) of shared 0294 and (occurred_at, id) of shared
// 0338, so no index is added here.
//
// A signal whose triage state is false_positive (E5.5a, issue 2407) is left
// out of every count: its newest review row says so (shared 0361). The
// reviewed signals are a small set next to the ledger, so the query
// computes the set once and anti-joins it (a hashed NOT IN over a NOT NULL
// column) rather than probing the reviews for every ledger row it scans.
var aggregateScope = `
  FROM elitea_runtime.security_signals AS s
 WHERE s.signal_type <> 'chain.epoch_link'
   AND (cardinality($1::text[]) = 0 OR ` + rowProjectSQL + `::text = ANY($1::text[]))
   AND s.occurred_at >= $2 AND s.occurred_at < $3
   AND s.id NOT IN (` + falsePositiveIDsSQL + `)`

// newestReviewSQL selects the ids of the signals whose newest review row
// is in the state the statement appends.
const newestReviewSQL = `SELECT r.signal_id FROM elitea_runtime.security_signal_reviews AS r
          WHERE r.seq = (SELECT max(n.seq) FROM elitea_runtime.security_signal_reviews AS n
                         WHERE n.signal_id = r.signal_id)
            AND r.state = `

// falsePositiveIDsSQL and resolvedIDsSQL are the signals in those states.
const (
	falsePositiveIDsSQL = newestReviewSQL + `'false_positive'`
	resolvedIDsSQL      = newestReviewSQL + `'resolved'`
)

// $4 the bucket width. Buckets are aligned on a fixed origin (UTC
// midnight of 2001-01-01, a Monday), not on the range start: a refresh a
// minute later moves the range but not the bucket edges, so the same hour
// of signals always lands in the same bucket, and a 1d bucket starts at
// UTC midnight.
var aggregateSeriesSQL = `
SELECT date_bin($4::interval, s.occurred_at, TIMESTAMPTZ '2001-01-01 00:00:00+00') AS bucket_start,
       s.category, s.severity, count(*)
` + aggregateScope + `
 GROUP BY 1, 2, 3
 ORDER BY 1, 2, 3`

// $4 the length of the top list.
var aggregateTopProjectsSQL = `
SELECT ` + rowProjectSQL + `, count(*)
` + aggregateScope + `
 GROUP BY 1
 ORDER BY 2 DESC, 1
 LIMIT $4`

var aggregateTopAgentsSQL = `
SELECT coalesce(s.agent_guid, s.actor_agent_guid, ` + oldAgent + `) AS agent, count(*)
` + aggregateScope + `
   AND coalesce(s.agent_guid, s.actor_agent_guid, ` + oldAgent + `) IS NOT NULL
 GROUP BY 1
 ORDER BY 2 DESC, 1
 LIMIT $4`

// Open: new (no review) or acknowledged. A resolved signal and a false
// positive are not open (E5.5a, issue 2407).
var aggregateOpenHighSQL = `
SELECT count(*)
` + aggregateScope + `
   AND s.severity IN ('high', 'critical')
   AND s.id NOT IN (` + resolvedIDsSQL + `)`

// The source is the detector's component, else the origin (a fact Main
// recorded itself has neither and reads as server). Only this query reads
// the chained form, and decoding it is the expensive part of an overview:
// it decodes at most the newest SourceSampleRows signals of the range
// (the 0338 index on occurred_at DESC, id DESC walks them in order), so a
// 90-day range over a large ledger costs a bounded scan, not one JSON
// parse per row of the range. $5 is the sample size.
var aggregateTopSourcesSQL = `
WITH sample AS (
    SELECT s.canonical
      FROM elitea_runtime.security_signals AS s
     WHERE s.signal_type <> 'chain.epoch_link'
       AND (cardinality($1::text[]) = 0 OR ` + rowProjectSQL + `::text = ANY($1::text[]))
       AND s.occurred_at >= $2 AND s.occurred_at < $3
       AND s.id NOT IN (` + falsePositiveIDsSQL + `)
     ORDER BY s.occurred_at DESC, s.id DESC
     LIMIT $5
)
SELECT coalesce(nullif(c.d #>> '{signal,detector,component}', ''),
                nullif(c.d #>> '{signal,origin}', ''), 'server') AS source, count(*)
  FROM sample
 CROSS JOIN LATERAL (SELECT convert_from(sample.canonical, 'UTF8')::jsonb AS d) AS c
 GROUP BY 1
 ORDER BY 2 DESC, 1
 LIMIT $4`

// SourceSampleRows bounds the signals the top sources decode: the newest
// this many of the range.
const SourceSampleRows = 100_000

// aggregateTimeoutSQL bounds every statement of one overview read.
const aggregateTimeoutSQL = `SET LOCAL statement_timeout = '15s'`

// Aggregate counts one range in one read-only, repeatable-read transaction,
// so the series, the top lists and the open count agree.
func (s *PostgresStore) Aggregate(ctx context.Context, q AggregateQuery) (AggregateCounts, error) {
	var out AggregateCounts
	partitions := partitionTexts(q.ProjectID, q.IncludePlatform)
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// One overview may not hold a pool connection for long: past the
		// limit it fails (500) and frees the connection.
		if _, err := tx.Exec(ctx, aggregateTimeoutSQL); err != nil {
			return fmt.Errorf("statement timeout: %w", err)
		}
		var err error
		if out.Series, err = collect(ctx, tx, aggregateSeriesSQL, func(row pgx.CollectableRow) (SeriesPoint, error) {
			var p SeriesPoint
			err := row.Scan(&p.BucketStart, &p.Category, &p.Severity, &p.Count)
			p.BucketStart = p.BucketStart.UTC()
			return p, err
		}, partitions, q.Since, q.Until, q.Bucket); err != nil {
			return fmt.Errorf("series: %w", err)
		}
		if out.TopProjects, err = collect(ctx, tx, aggregateTopProjectsSQL, func(row pgx.CollectableRow) (ProjectCount, error) {
			var p ProjectCount
			var project objectids.ProjectID
			err := row.Scan(&project, &p.Count)
			p.ProjectID = projectOrNull(project)
			return p, err
		}, partitions, q.Since, q.Until, q.TopN); err != nil {
			return fmt.Errorf("top projects: %w", err)
		}
		if out.TopAgents, err = collect(ctx, tx, aggregateTopAgentsSQL, func(row pgx.CollectableRow) (AgentCount, error) {
			var a AgentCount
			return a, row.Scan(&a.AgentID, &a.Count)
		}, partitions, q.Since, q.Until, q.TopN); err != nil {
			return fmt.Errorf("top agents: %w", err)
		}
		if out.TopSources, err = collect(ctx, tx, aggregateTopSourcesSQL, func(row pgx.CollectableRow) (SourceCount, error) {
			var c SourceCount
			return c, row.Scan(&c.Source, &c.Count)
		}, partitions, q.Since, q.Until, q.TopN, SourceSampleRows); err != nil {
			return fmt.Errorf("top sources: %w", err)
		}
		if err := tx.QueryRow(ctx, aggregateOpenHighSQL, partitions, q.Since, q.Until).Scan(&out.OpenHighSeverity); err != nil {
			return fmt.Errorf("open high severity: %w", err)
		}
		return nil
	})
	if err != nil {
		return AggregateCounts{}, fmt.Errorf("aggregate security signals: %w", err)
	}
	return out, nil
}

func collect[T any](ctx context.Context, tx pgx.Tx, sql string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}
