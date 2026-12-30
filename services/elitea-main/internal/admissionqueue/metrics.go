// Package admissionqueue serves the age of the agent command queue: how long
// the oldest admitted run has waited for elitea-main to publish its command
// (ADR-0074, issue 4840).
//
//   - admission_queue_age_seconds{capability}: the age of the oldest outbox
//     row of that agent capability that is neither published nor retired
//     (0 when none waits). It is a query, not a count kept in memory, so every
//     replica reports the same value; alert on max(). The read is cached for
//     five seconds, so a scrape every second costs one query. A read that
//     fails writes the family's header and no sample, never a last or a
//     seeded value, so the series goes stale and absent() fires.
//
// The label is the capability, a closed set of two agent capabilities; no
// series names a project, a user or a run.
package admissionqueue

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// MetricQueueAge is the family's name.
const MetricQueueAge = "admission_queue_age_seconds"

// Capabilities are the label values, in exposition order.
var Capabilities = []string{"agent.execute.application.v1", "agent.execute.adhoc.v1"}

const (
	// CacheTTL is how long one read serves scrapes.
	CacheTTL     = 5 * time.Second
	queryTimeout = 2 * time.Second
)

// DB is the part of the pool the metric reads with.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Metrics writes the family. Safe for concurrent scrapes.
type Metrics struct {
	db  DB
	now func() time.Time

	mu      sync.Mutex
	readAt  time.Time
	ages    map[string]float64
	readErr error
}

// NewMetrics builds the metric over db. A nil db writes the header only.
func NewMetrics(db DB) *Metrics {
	return &Metrics{db: db, now: time.Now}
}

const oldestWaitingSQL = `
SELECT j.capability_id,
       COALESCE(EXTRACT(EPOCH FROM statement_timestamp() - min(o.created_at)), 0)::double precision
FROM elitea_runtime.command_outbox AS o
JOIN elitea_runtime.execution_jobs AS j
  ON j.execution_id = o.execution_id AND j.generation = o.generation
WHERE o.published_at IS NULL
  AND o.retired_at IS NULL
  AND j.state = 'PENDING'
  AND j.capability_id = ANY($1::text[])
GROUP BY j.capability_id`

func (m *Metrics) read(ctx context.Context) (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := m.db.Query(ctx, oldestWaitingSQL, Capabilities)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ages := make(map[string]float64, len(Capabilities))
	for _, capability := range Capabilities {
		ages[capability] = 0
	}
	for rows.Next() {
		var capability string
		var age float64
		if err := rows.Scan(&capability, &age); err != nil {
			return nil, err
		}
		if age < 0 {
			age = 0
		}
		ages[capability] = age
	}
	return ages, rows.Err()
}

func (m *Metrics) cached(ctx context.Context) (map[string]float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.readAt.IsZero() && m.now().Sub(m.readAt) < CacheTTL {
		return m.ages, m.readErr
	}
	ages, err := m.read(ctx)
	m.readAt, m.ages, m.readErr = m.now(), ages, err
	return ages, err
}

// WriteTextContext writes the family in the Prometheus text format.
func (m *Metrics) WriteTextContext(ctx context.Context, w io.Writer) error {
	if _, err := fmt.Fprintf(w, "# HELP %s Seconds the oldest admitted agent run has waited for its command to be published.\n# TYPE %s gauge\n", MetricQueueAge, MetricQueueAge); err != nil {
		return err
	}
	if m == nil || m.db == nil {
		return nil
	}
	ages, err := m.cached(ctx)
	if err != nil {
		return nil
	}
	for _, capability := range Capabilities {
		if _, err := fmt.Fprintf(w, "%s{capability=%q} %g\n", MetricQueueAge, capability, ages[capability]); err != nil {
			return err
		}
	}
	return nil
}
