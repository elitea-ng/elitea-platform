package auditexport

// The expiry loss monitor (ADR-0058 "Expiry before export", story E4.9,
// issue 2396). A retention sweeper (the scheduler's admin audit and signal
// ledger sweepers, Main's run step retention) that deletes, after the
// export grace, rows an enabled sink had not received writes one row per
// sink into elitea_runtime.audit_export_expiry_losses in the delete's
// transaction. This monitor claims the rows not yet signalled, raises
// platform.export_degraded once per row and marks it, in one transaction;
// after the commit it adds the row's count to
// elitea_audit_export_expired_unexported_total{stream,sink}. The scheduler
// never calls Main: the table is the channel.
//
// A refused signal (the ingester counts it as dropped) still marks the row
// and counts the loss, so one bad row cannot wedge the monitor; a database
// error rolls the pass back and the next one retries it (the event id is
// derived from the row id, so a retried signal is stored once). Replicas
// claim disjoint rows (FOR UPDATE SKIP LOCKED). The monitor runs whether or
// not this replica exports: a loss is recorded by the sweepers on every
// install with an enabled sink record.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// DefaultLossPollInterval is how often the monitor looks for new loss rows.
const DefaultLossPollInterval = time.Minute

// lossBatch bounds the rows one pass claims.
const lossBatch = 100

// lossStreams are the streams a sweeper records losses for; every enabled
// sink gets a series per stream at 0.
var lossStreams = []string{StreamAdminAudit, StreamRunSteps, StreamSecuritySignals}

const (
	lossTablePresentSQL = `SELECT to_regclass('elitea_runtime.audit_export_expiry_losses') IS NOT NULL
	AND to_regclass('elitea_runtime.audit_export_sinks') IS NOT NULL`
	lossSinksSQL   = `SELECT name FROM elitea_runtime.audit_export_sinks WHERE enabled ORDER BY name`
	claimLossesSQL = `
SELECT id, stream, sink_name, rows, oldest_at, newest_at, recorded_at
  FROM elitea_runtime.audit_export_expiry_losses
 WHERE signalled_at IS NULL
 ORDER BY id
 LIMIT $1
   FOR UPDATE SKIP LOCKED`
	markLossesSQL = `UPDATE elitea_runtime.audit_export_expiry_losses SET signalled_at = clock_timestamp() WHERE id = ANY($1::bigint[])`
)

// LossSignaller raises the signal of one loss row on tx
// (securitysignal.Ingester.IngestExportLoss). An error that wraps
// securitysignal.ErrRejected is a refusal; any other fails the pass.
type LossSignaller func(ctx context.Context, tx pgx.Tx, loss securitysignal.ExportLoss) error

// LossDB is the slice of *pgxpool.Pool the monitor uses.
type LossDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LossMonitor raises and counts the expiry losses. It is an ExtraMetrics.
type LossMonitor struct {
	db       LossDB
	signal   LossSignaller
	logger   *slog.Logger
	interval time.Duration

	mu   sync.Mutex
	lost map[[2]string]int64
}

// NewLossMonitor builds the monitor. db and signal are required.
func NewLossMonitor(db LossDB, signal LossSignaller, interval time.Duration, logger *slog.Logger) (*LossMonitor, error) {
	if db == nil || signal == nil {
		return nil, errors.New("audit export loss monitor needs a database and a signaller")
	}
	if interval <= 0 {
		interval = DefaultLossPollInterval
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &LossMonitor{db: db, signal: signal, logger: logger, interval: interval, lost: map[[2]string]int64{}}, nil
}

// Poll runs one pass: it creates the series of every enabled sink at 0,
// then raises, marks and counts up to lossBatch new loss rows. It returns
// how many rows it handled.
func (m *LossMonitor) Poll(ctx context.Context) (int, error) {
	var present bool
	if err := m.db.QueryRow(ctx, lossTablePresentSQL).Scan(&present); err != nil {
		return 0, fmt.Errorf("check the expiry loss table: %w", err)
	}
	if !present {
		return 0, nil
	}
	if err := m.registerSinks(ctx); err != nil {
		return 0, err
	}
	var handled []securitysignal.ExportLoss
	err := pgx.BeginFunc(ctx, m.db, func(tx pgx.Tx) error {
		handled = nil
		rows, err := tx.Query(ctx, claimLossesSQL, lossBatch)
		if err != nil {
			return err
		}
		losses, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (securitysignal.ExportLoss, error) {
			var l securitysignal.ExportLoss
			err := r.Scan(&l.ID, &l.Stream, &l.Sink, &l.Rows, &l.Oldest, &l.Newest, &l.RecordedAt)
			return l, err
		})
		if err != nil {
			return err
		}
		ids := make([]int64, 0, len(losses))
		for _, l := range losses {
			if err := m.signal(ctx, tx, l); err != nil && !errors.Is(err, securitysignal.ErrRejected) {
				return fmt.Errorf("raise platform.export_degraded for loss %d: %w", l.ID, err)
			}
			ids = append(ids, l.ID)
		}
		if len(ids) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, markLossesSQL, ids); err != nil {
			return err
		}
		handled = losses
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("audit export loss monitor: %w", err)
	}
	// Counted after the commit, so a rolled-back pass counts nothing and
	// its retry counts once.
	m.mu.Lock()
	for _, l := range handled {
		m.lost[[2]string{l.Stream, l.Sink}] += l.Rows
	}
	m.mu.Unlock()
	for _, l := range handled {
		m.logger.Warn("audit export: rows expired before an enabled sink received them were deleted after the export grace",
			"stream", l.Stream, "sink", l.Sink, "rows", l.Rows,
			"oldest", l.Oldest.UTC().Format(time.RFC3339), "newest", l.Newest.UTC().Format(time.RFC3339))
	}
	return len(handled), nil
}

// registerSinks creates the series of every enabled sink at 0: a counter
// that first appears at its first loss makes increase() see no change.
func (m *LossMonitor) registerSinks(ctx context.Context) error {
	rows, err := m.db.Query(ctx, lossSinksSQL)
	if err != nil {
		return fmt.Errorf("list the export sinks: %w", err)
	}
	sinks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the export sinks: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, sink := range sinks {
		for _, stream := range lossStreams {
			m.lost[[2]string{stream, sink}] += 0
		}
	}
	return nil
}

// Run polls until ctx ends. A failed pass is logged (at most once a
// minute) and retried on the next tick.
func (m *LossMonitor) Run(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	var lastLog time.Time
	for {
		for {
			n, err := m.Poll(ctx)
			if err != nil {
				if ctx.Err() == nil && time.Since(lastLog) >= time.Minute {
					lastLog = time.Now()
					m.logger.Error("audit export loss monitor pass failed; retrying on the next poll", "err", err)
				}
				break
			}
			if n < lossBatch {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Lost reports one series (tests).
func (m *LossMonitor) Lost(stream, sink string) (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.lost[[2]string{stream, sink}]
	return v, ok
}

// WriteTextContext writes elitea_audit_export_expired_unexported_total.
func (m *LossMonitor) WriteTextContext(_ context.Context, w io.Writer) error {
	m.mu.Lock()
	keys := make([][2]string, 0, len(m.lost))
	for k := range m.lost {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	var b strings.Builder
	b.WriteString("# HELP elitea_audit_export_expired_unexported_total Rows retention deleted after the export grace before an enabled sink received them, by stream and sink.\n")
	b.WriteString("# TYPE elitea_audit_export_expired_unexported_total counter\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "elitea_audit_export_expired_unexported_total{stream=%q,sink=%q} %d\n", k[0], k[1], m.lost[k])
	}
	m.mu.Unlock()
	_, err := io.WriteString(w, b.String())
	return err
}
