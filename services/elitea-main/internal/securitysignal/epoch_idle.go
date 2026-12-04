package securitysignal

// Idle epoch rotation (ADR-0058 decision 4 "Ledger", story E0.7b, issue
// 2332).
//
// An append rotates a partition whose open epoch is due (epoch.go). A
// partition with no new signal would keep its open epoch forever, and
// retention, which deletes closed epochs only, would never delete it: the
// security_signal maximum would not hold for an idle project. The idle
// rotator closes such an epoch without a signal: under the partition head
// lock it moves the head to an empty next epoch and writes the signed link
// row there, in one transaction, exactly as an append's rotation does. The
// epoch it closes is then deleted by the elitea-scheduler epoch sweeper
// once its newest row is past the maximum.
//
// An epoch that holds only its link row is never rotated idle: it holds no
// signal, so retention has nothing to delete there, and rotating it would
// add a link-only epoch per week or month to every idle partition. Its next
// append rotates it by the ordinary rule when it is due.
//
// Every Main replica runs one rotator. A pass lists the candidates without
// a lock, then claims each head with FOR UPDATE SKIP LOCKED in its own
// transaction and checks the rule again under the lock: a head that a
// writer or another replica holds is skipped for the pass, and a head that
// a concurrent append already rotated is no longer due. So exactly one
// rotation happens per epoch, whoever gets the lock first. The rule's clock
// is the database clock read under the lock (clock_timestamp()), as for an
// append; Config.Now replaces it in tests.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// Idle rotation bounds. The interval is short against the shortest epoch (a
// week), so an idle epoch closes at most an hour after its boundary.
const (
	DefaultIdleRotationInterval = time.Hour
	DefaultIdleRotationBatch    = 100
)

// idleCandidatesSQL lists open epochs that hold a signal row and whose
// boundary passed at $1 (NULL: the database clock), oldest first. The
// month of a project partition is added in UTC; the Go rule (EpochRotationDue)
// decides again under the lock.
const idleCandidatesSQL = `
SELECT h.partition, h.epoch
  FROM elitea_runtime.security_signal_heads AS h
  JOIN elitea_runtime.security_signals AS s
    ON s.partition = h.partition AND s.epoch = h.epoch AND s.partition_seq = 1
 WHERE h.last_seq > 0
   AND (h.last_seq >= 2 OR s.signal_type <> 'chain.epoch_link')
   AND CASE WHEN h.partition = '0'
            THEN s.recorded_at + interval '7 days'
            ELSE ((s.recorded_at AT TIME ZONE 'UTC') + interval '1 month') AT TIME ZONE 'UTC'
       END <= coalesce($1::timestamptz, clock_timestamp())
 ORDER BY s.recorded_at, h.partition
 LIMIT $2`

// claimIdleHeadSQL locks one head if no one holds it, and reads what the
// rotation rule needs: the open epoch, its head, its first row's time and
// type, and the database clock.
const claimIdleHeadSQL = `
SELECT h.epoch, h.last_seq, h.last_hash, s.recorded_at, s.signal_type, clock_timestamp()
  FROM elitea_runtime.security_signal_heads AS h
  JOIN elitea_runtime.security_signals AS s
    ON s.partition = h.partition AND s.epoch = h.epoch AND s.partition_seq = 1
 WHERE h.partition = $1
   FOR UPDATE OF h SKIP LOCKED`

// IdleRotatorDB is what the idle rotator runs on: a pool.
type IdleRotatorDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// IdleRotatorConfig builds an IdleRotator.
type IdleRotatorConfig struct {
	DB IdleRotatorDB
	// Ingester's appender writes the links, with its signer; required.
	Ingester *Ingester
	// Interval between passes; DefaultIdleRotationInterval when zero or
	// negative.
	Interval time.Duration
	// Batch bounds the candidates of one pass; DefaultIdleRotationBatch
	// when zero or negative.
	Batch int
	// Now replaces the database clock of the rule; nil uses it. Tests set it.
	Now    func() time.Time
	Meter  metric.Meter
	Logger *slog.Logger
}

// IdleRotator closes idle open epochs.
type IdleRotator struct {
	db       IdleRotatorDB
	appender *Appender
	interval time.Duration
	batch    int
	now      func() time.Time
	logger   *slog.Logger
	counter  metric.Int64Counter
}

// NewIdleRotator builds the idle rotator.
func NewIdleRotator(cfg IdleRotatorConfig) (*IdleRotator, error) {
	if cfg.DB == nil || cfg.Ingester == nil {
		return nil, errors.New("security signal idle rotator needs a database and an ingester")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultIdleRotationInterval
	}
	if cfg.Batch <= 0 {
		cfg.Batch = DefaultIdleRotationBatch
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("elitea-main")
	}
	counter, err := cfg.Meter.Int64Counter(metricIdleRotation,
		metric.WithDescription("Idle security signal epochs the rotator handled, by result (rotated, skipped, failed)."))
	if err != nil {
		counter = nil
	}
	return &IdleRotator{
		db: cfg.DB, appender: cfg.Ingester.appender, interval: cfg.Interval, batch: cfg.Batch,
		now: cfg.Now, logger: cfg.Logger, counter: counter,
	}, nil
}

// metricIdleRotation counts the candidates of the idle rotator. The
// Prometheus exporter writes it as
// elitea_security_signal_idle_rotation_total. result is rotated, skipped
// (another replica or a writer held the head, or it was no longer due) or
// failed (retried on the next pass).
const metricIdleRotation = "elitea.security_signal.idle_rotation"

// IdleRotation says what one pass did.
type IdleRotation struct {
	Rotated int
	Skipped int
	Failed  int
}

func (r *IdleRotator) count(ctx context.Context, result string, n int) {
	if r.counter == nil || n == 0 {
		return
	}
	r.counter.Add(context.WithoutCancel(ctx), int64(n), metric.WithAttributes(attribute.String("result", result)))
}

// Run makes a pass at once and then every interval until ctx ends. A failed
// pass is logged; the next one retries. It never stops Main.
func (r *IdleRotator) Run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		if _, err := r.Rotate(ctx); err != nil && ctx.Err() == nil {
			r.logger.WarnContext(ctx, "security signal idle epoch rotation failed; the next pass retries", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Rotate makes one pass: it lists up to Batch idle epochs that are due and
// rotates each in its own transaction. The error is the candidate listing's;
// a candidate that fails is counted and left for the next pass.
func (r *IdleRotator) Rotate(ctx context.Context) (IdleRotation, error) {
	var res IdleRotation
	var at *time.Time
	if r.now != nil {
		t := r.now()
		at = &t
	}
	type candidate struct {
		partition string
		epoch     int64
	}
	rows, err := r.db.Query(ctx, idleCandidatesSQL, at, r.batch)
	if err != nil {
		return res, fmt.Errorf("list idle security signal epochs: %w", err)
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.partition, &c.epoch); err != nil {
			rows.Close()
			return res, fmt.Errorf("list idle security signal epochs: %w", err)
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("list idle security signal epochs: %w", err)
	}
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		rotated, err := r.rotateOne(ctx, c.partition, c.epoch)
		switch {
		case err != nil:
			res.Failed++
			r.logger.WarnContext(ctx, "security signal idle epoch not rotated; the next pass retries",
				"partition_kind", partitionKind(c.partition), "error", err)
		case rotated:
			res.Rotated++
		default:
			res.Skipped++
		}
	}
	r.count(ctx, "rotated", res.Rotated)
	r.count(ctx, "skipped", res.Skipped)
	r.count(ctx, "failed", res.Failed)
	return res, nil
}

// rotateOne claims the head of partition and rotates its open epoch when it
// is still epoch, still holds a signal row and is still due.
func (r *IdleRotator) rotateOne(ctx context.Context, partition string, epoch int64) (bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var (
		headEpoch, lastSeq int64
		lastHash           []byte
		start, dbNow       time.Time
		firstType          string
	)
	err = tx.QueryRow(ctx, claimIdleHeadSQL, partition).Scan(&headEpoch, &lastSeq, &lastHash, &start, &firstType, &dbNow)
	if errors.Is(err, pgx.ErrNoRows) {
		// Held by a writer or another replica, or gone: not this pass.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := dbNow
	if r.now != nil {
		now = r.now()
	}
	if headEpoch != epoch || lastSeq < 1 || (lastSeq == 1 && firstType == EpochLinkType) ||
		!EpochRotationDue(partition, start, now) {
		return false, nil
	}
	if len(lastHash) != len(securityaudit.Hash{}) {
		return false, fmt.Errorf("partition head hash has length %d", len(lastHash))
	}
	var prev securityaudit.Hash
	copy(prev[:], lastHash)
	if _, err := r.appender.rotate(ctx, tx, partition, epoch, lastSeq, prev, now); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func partitionKind(partition string) string {
	if partition == PlatformPartition {
		return "platform"
	}
	return "project"
}
