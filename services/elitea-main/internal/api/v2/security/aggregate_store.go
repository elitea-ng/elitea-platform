package security

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The aggregate queries. Every filter is a bound parameter and no
// identifier is built from input (the style of eliteacore/audit_query.go).
// Each reads the same range of the ledger: $1 the partition (NULL: every
// partition, the platform's included), $2 and $3 the time range. Epoch link
// rows are chain records, never signals. No query joins the surrogate
// table: the answer is counts.
//
// The scan uses the ledger's indexes on (project_id, occurred_at) and
// (severity, occurred_at) of shared 0294 and (occurred_at, id) of shared
// 0338, so no index is added here.
const aggregateScope = `
  FROM elitea_runtime.security_signals AS s
 WHERE s.signal_type <> 'chain.epoch_link'
   AND ($1::bigint IS NULL OR s.project_id = $1)
   AND s.occurred_at >= $2 AND s.occurred_at < $3`

// $4 the bucket width; buckets are aligned on the range start.
const aggregateSeriesSQL = `
SELECT date_bin($4::interval, s.occurred_at, $2::timestamptz) AS bucket_start, s.category, s.severity, count(*)
` + aggregateScope + `
 GROUP BY 1, 2, 3
 ORDER BY 1, 2, 3`

// $4 the length of the top list.
const aggregateTopProjectsSQL = `
SELECT s.project_id, count(*)
` + aggregateScope + `
 GROUP BY 1
 ORDER BY 2 DESC, 1
 LIMIT $4`

const aggregateTopAgentsSQL = `
SELECT coalesce(s.agent_id, s.actor_agent_id) AS agent, count(*)
` + aggregateScope + `
   AND coalesce(s.agent_id, s.actor_agent_id) IS NOT NULL
 GROUP BY 1
 ORDER BY 2 DESC, 1
 LIMIT $4`

// Open: not reviewed. Until the triage state of E5.5a (issue 2407) exists
// every signal is open; E5.5a adds the reviewed exclusion here.
const aggregateOpenHighSQL = `
SELECT count(*)
` + aggregateScope + `
   AND s.severity IN ('high', 'critical')`

// The source is the detector's component, else the origin (a fact Main
// recorded itself has neither and reads as server). Only this query reads
// the chained form.
const aggregateTopSourcesSQL = `
SELECT coalesce(nullif(c.d #>> '{signal,detector,component}', ''),
                nullif(c.d #>> '{signal,origin}', ''), 'server') AS source, count(*)
  FROM elitea_runtime.security_signals AS s
 CROSS JOIN LATERAL (SELECT convert_from(s.canonical, 'UTF8')::jsonb AS d) AS c
 WHERE s.signal_type <> 'chain.epoch_link'
   AND ($1::bigint IS NULL OR s.project_id = $1)
   AND s.occurred_at >= $2 AND s.occurred_at < $3
 GROUP BY 1
 ORDER BY 2 DESC, 1
 LIMIT $4`

// Aggregate counts one range in one read-only, repeatable-read transaction,
// so the series, the top lists and the open count agree.
func (s *PostgresStore) Aggregate(ctx context.Context, q AggregateQuery) (AggregateCounts, error) {
	var out AggregateCounts
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if out.Series, err = collect(ctx, tx, aggregateSeriesSQL, func(row pgx.CollectableRow) (SeriesPoint, error) {
			var p SeriesPoint
			err := row.Scan(&p.BucketStart, &p.Category, &p.Severity, &p.Count)
			p.BucketStart = p.BucketStart.UTC()
			return p, err
		}, q.ProjectID, q.Since, q.Until, q.Bucket); err != nil {
			return fmt.Errorf("series: %w", err)
		}
		if out.TopProjects, err = collect(ctx, tx, aggregateTopProjectsSQL, func(row pgx.CollectableRow) (ProjectCount, error) {
			var p ProjectCount
			return p, row.Scan(&p.ProjectID, &p.Count)
		}, q.ProjectID, q.Since, q.Until, q.TopN); err != nil {
			return fmt.Errorf("top projects: %w", err)
		}
		if out.TopAgents, err = collect(ctx, tx, aggregateTopAgentsSQL, func(row pgx.CollectableRow) (AgentCount, error) {
			var a AgentCount
			return a, row.Scan(&a.AgentID, &a.Count)
		}, q.ProjectID, q.Since, q.Until, q.TopN); err != nil {
			return fmt.Errorf("top agents: %w", err)
		}
		if out.TopSources, err = collect(ctx, tx, aggregateTopSourcesSQL, func(row pgx.CollectableRow) (SourceCount, error) {
			var c SourceCount
			return c, row.Scan(&c.Source, &c.Count)
		}, q.ProjectID, q.Since, q.Until, q.TopN); err != nil {
			return fmt.Errorf("top sources: %w", err)
		}
		if err := tx.QueryRow(ctx, aggregateOpenHighSQL, q.ProjectID, q.Since, q.Until).Scan(&out.OpenHighSeverity); err != nil {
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
