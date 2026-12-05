package securitysignal

// The address sweeper (ADR-0058 decision 7, story E7.4, issue 2432): it
// truncates the clear client key of a ledger row to its /24 or /48
// (TruncatedClientKey) once the row is older than the delay, which is never
// shorter than the longest registered rule window, so a rule that counts per
// client key still sees the clear value.
//
// Every replica runs one, like the window sweeper: a sweep claims a bounded
// batch with FOR UPDATE SKIP LOCKED and writes it with one UPDATE in the
// same transaction, so two replicas never take the same row, and a row that
// is already truncated is never selected again (the partial index of shared
// 0311 holds only the rows still in clear). It keeps no memory state.
//
// The UPDATE touches the side column client_key only. The chained form
// holds the keyed digest of the client key, not the key, so the chain and
// the epoch links still verify; the append-only trigger of 0294 refuses any
// UPDATE of a chained column, so a statement that named one would fail
// loudly.
//
// A row of an epoch an active legal hold pins (security_signal_epoch_pinned
// of shared 0308) is not truncated while the hold is active; the first
// sweep after the release truncates it. Erasure (subjects.go) still nulls
// the clear key of a held row: an erased person's address is gone either
// way.
//
// A key that is not an address or a prefix the sweeper can truncate is set
// to NULL: truncation never widens data and never keeps a clear value it
// cannot read. Addresses are never logged; the log and the counter carry
// counts only.
//
// Maintenance mode does not pause it: maintenance pauses dispatch, and this
// is a data minimisation duty, like the window sweeper (which is not gated
// either).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// addressPendingPredicate selects a row whose clear client key is not yet
// in the truncated canonical form. It is the predicate of the partial index
// security_signals_address_pending (shared 0311), character for character,
// so the planner uses the index; a test keeps the two equal and checks the
// pattern against IsTruncatedClientKey.
const addressPendingPredicate = `client_key IS NOT NULL
          AND client_key !~ '` + truncatedClientKeyPattern + `'`

// truncatedClientKeyPattern matches the canonical truncated forms exactly:
// a /24 of an IPv4 address (dotted decimal without leading zeros, last
// octet 0) and a /48 of an IPv6 address (at most three hextets without
// leading zeros, then ::).
const truncatedClientKeyPattern = `^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.0/24|(([1-9a-f][0-9a-f]{0,3}|0)(:([1-9a-f][0-9a-f]{0,3}|0)){0,2})?::/48)$`

// selectAddressBatchSQL reads the next slice of rows still in clear that
// are older than $1, after the cursor ($3, $4; a NULL $3 starts at the
// oldest row), at most $2 of them, in (recorded_at, id) order through the
// partial index. It locks nothing. The pin test runs once per epoch of the
// slice, never per row and never over the whole backlog, so a batch costs
// the same however large the backlog is, and held rows are walked past
// instead of read again on every batch. Epoch link rows are chain records
// with no client key; they are left out by name too, so a link can never
// be claimed (TestLedgerReadersKnowEpochLinks).
const selectAddressBatchSQL = `
WITH cand AS MATERIALIZED (
    SELECT id, partition, epoch, recorded_at
      FROM elitea_runtime.security_signals
     WHERE ` + addressPendingPredicate + `
       AND recorded_at < $1
       AND signal_type <> '` + EpochLinkType + `'
       AND ($3::timestamptz IS NULL OR (recorded_at, id) > ($3::timestamptz, $4::bigint))
     ORDER BY recorded_at, id
     LIMIT $2
), ep AS MATERIALIZED (
    SELECT d.partition, d.epoch,
           elitea_runtime.security_signal_epoch_pinned(d.partition, d.epoch) AS pinned
      FROM (SELECT DISTINCT partition, epoch FROM cand) AS d
)
SELECT c.id, c.recorded_at, ep.pinned
  FROM cand AS c
  JOIN ep ON ep.partition = c.partition AND ep.epoch = c.epoch
 ORDER BY c.recorded_at, c.id`

// claimAddressBatchSQL locks the free rows of a slice. SKIP LOCKED leaves a
// row another replica holds to that replica; the predicate is checked again
// on the locked row, so a row another replica truncated meanwhile is not
// taken twice.
const claimAddressBatchSQL = `
SELECT id, client_key
  FROM elitea_runtime.security_signals
 WHERE id = ANY($1::bigint[])
   AND ` + addressPendingPredicate + `
   AND signal_type <> '` + EpochLinkType + `'
 ORDER BY id
   FOR UPDATE SKIP LOCKED`

// updateAddressBatchSQL writes the truncated keys of a claimed batch: the
// side column only. A NULL in $2 drops a key that cannot be truncated.
const updateAddressBatchSQL = `
UPDATE elitea_runtime.security_signals AS s
   SET client_key = v.client_key
  FROM unnest($1::bigint[], $2::text[]) AS v(id, client_key)
 WHERE s.id = v.id`

// metricAddressTruncated counts the clear client keys the sweeper
// truncated (result truncated) or dropped (result dropped).
const metricAddressTruncated = "elitea.security_signal.address_truncated"

// AddressSweeperConfig builds an AddressSweeper.
type AddressSweeperConfig struct {
	DB SweeperDB
	// Delay is the configured delay (Config.AddressLedgerDelay); zero
	// means automatic (see Delay).
	Delay time.Duration
	// LongestRuleWindow answers the longest window of the registered rules,
	// read at every sweep so an override that lengthens a rule lengthens the
	// delay; nil means none (MinAddressLedgerDelay holds).
	LongestRuleWindow func() time.Duration
	// Interval between sweeps; zero means DefaultAddressSweepInterval.
	Interval time.Duration
	// Batch bounds the rows one statement takes; zero means
	// DefaultAddressSweepBatch.
	Batch int
	// MaxBatches bounds the batches of one sweep, so one sweep never holds
	// the replica for long; zero means 20.
	MaxBatches int
	// Now is the sweeper's clock (the cutoff is Now minus the delay); nil
	// means time.Now. Tests set it.
	Now    func() time.Time
	Meter  metric.Meter
	Logger *slog.Logger
}

// AddressSweeper truncates the clear client keys of the ledger.
type AddressSweeper struct {
	db          SweeperDB
	delay       time.Duration
	longest     func() time.Duration
	interval    time.Duration
	batch       int
	maxBatches  int
	now         func() time.Time
	logger      *slog.Logger
	counter     metric.Int64Counter
	truncatedOK metric.AddOption
	droppedOK   metric.AddOption

	// mu guards the cursor: where the next sweep resumes. It survives
	// sweeps so a backlog longer than MaxBatches slices (held rows
	// included) is walked to its end over several sweeps, then starts
	// again at the oldest row.
	mu     sync.Mutex
	cursor addressCursor
}

// addressCursor is the (recorded_at, id) of the last row a sweep read;
// the zero value starts at the oldest row.
type addressCursor struct {
	set bool
	at  time.Time
	id  int64
}

func (c addressCursor) args() (any, int64) {
	if !c.set {
		return nil, 0
	}
	return c.at, c.id
}

// ErrAddressLedgerDelay refuses a delay shorter than the longest rule
// window.
var ErrAddressLedgerDelay = errors.New("security signal address ledger delay is shorter than the longest rule window")

// ValidateAddressLedgerDelay refuses a configured delay that is shorter than
// the longest registered rule window, naming the chart key: a rule that
// counts per client key must still see the clear value.
func ValidateAddressLedgerDelay(delay, longestRuleWindow time.Duration) error {
	if delay != 0 && delay < longestRuleWindow {
		return fmt.Errorf("%w: %s (chart key %s) is %s and the longest rule window is %s",
			ErrAddressLedgerDelay, AddressLedgerDelayEnv, ChartKey(AddressLedgerDelayEnv), delay, longestRuleWindow)
	}
	return nil
}

// NewAddressSweeper builds an address sweeper. It refuses a delay shorter
// than the longest rule window at this moment.
func NewAddressSweeper(cfg AddressSweeperConfig) (*AddressSweeper, error) {
	if cfg.DB == nil {
		return nil, errors.New("security signal address sweeper needs a database")
	}
	s := &AddressSweeper{
		db: cfg.DB, delay: cfg.Delay, longest: cfg.LongestRuleWindow,
		interval: cfg.Interval, batch: cfg.Batch, maxBatches: cfg.MaxBatches,
		now: cfg.Now, logger: cfg.Logger,
	}
	if s.interval <= 0 {
		s.interval = DefaultAddressSweepInterval
	}
	if s.batch <= 0 {
		s.batch = DefaultAddressSweepBatch
	}
	if s.maxBatches <= 0 {
		s.maxBatches = 20
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.longest != nil {
		if err := ValidateAddressLedgerDelay(s.delay, s.longest()); err != nil {
			return nil, err
		}
	}
	meter := cfg.Meter
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	counter, err := meter.Int64Counter(metricAddressTruncated,
		metric.WithDescription("Clear client keys of the security signal ledger truncated (result truncated) or dropped as unreadable (result dropped)."))
	if err != nil {
		return nil, err
	}
	s.counter = counter
	s.truncatedOK = metric.WithAttributeSet(attribute.NewSet(attribute.String("result", "truncated")))
	s.droppedOK = metric.WithAttributeSet(attribute.NewSet(attribute.String("result", "dropped")))
	return s, nil
}

// Delay is the effective delay at this moment: the longest of the
// configured delay, MinAddressLedgerDelay and the longest rule window.
func (s *AddressSweeper) Delay() time.Duration {
	d := max(s.delay, MinAddressLedgerDelay)
	if s.longest != nil {
		d = max(d, s.longest())
	}
	return d
}

// AddressSweepResult is what one sweep did.
type AddressSweepResult struct {
	Truncated int
	Dropped   int
}

// Sweep runs batches from the cursor until a slice comes back short (the
// end of the backlog: the cursor starts again at the oldest row) or
// MaxBatches ran (the next sweep resumes at the cursor).
func (s *AddressSweeper) Sweep(ctx context.Context) (AddressSweepResult, error) {
	var total AddressSweepResult
	cutoff := s.now().Add(-s.Delay())
	s.mu.Lock()
	cursor := s.cursor
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.cursor = cursor
		s.mu.Unlock()
	}()
	for range s.maxBatches {
		got, next, read, err := s.sweepBatch(ctx, cutoff, cursor)
		total.Truncated += got.Truncated
		total.Dropped += got.Dropped
		if err != nil {
			return total, err
		}
		if read < s.batch {
			cursor = addressCursor{}
			break
		}
		cursor = next
	}
	return total, nil
}

// sweepBatch reads one slice after the cursor and truncates its free rows,
// in one transaction. next is the cursor after the slice, read the rows the
// slice held (held and claimed by another replica included).
func (s *AddressSweeper) sweepBatch(ctx context.Context, cutoff time.Time, cursor addressCursor) (AddressSweepResult, addressCursor, int, error) {
	var res AddressSweepResult
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return res, cursor, 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	at, id := cursor.args()
	rows, err := tx.Query(ctx, selectAddressBatchSQL, cutoff, s.batch, at, id)
	if err != nil {
		return res, cursor, 0, err
	}
	var (
		free []int64
		read int
		next = cursor
	)
	for rows.Next() {
		var (
			rowID      int64
			recordedAt time.Time
			pinned     bool
		)
		if err := rows.Scan(&rowID, &recordedAt, &pinned); err != nil {
			rows.Close()
			return res, cursor, 0, err
		}
		read++
		next = addressCursor{set: true, at: recordedAt, id: rowID}
		if !pinned {
			free = append(free, rowID)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, cursor, 0, err
	}
	if len(free) == 0 {
		return res, next, read, nil
	}
	rows, err = tx.Query(ctx, claimAddressBatchSQL, free)
	if err != nil {
		return res, cursor, 0, err
	}
	var (
		ids  []int64
		keys []*string
	)
	for rows.Next() {
		var (
			rowID int64
			key   string
		)
		if err := rows.Scan(&rowID, &key); err != nil {
			rows.Close()
			return AddressSweepResult{}, cursor, 0, err
		}
		ids = append(ids, rowID)
		if truncated, ok := TruncatedClientKey(key); ok {
			keys = append(keys, &truncated)
			res.Truncated++
		} else {
			keys = append(keys, nil)
			res.Dropped++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return AddressSweepResult{}, cursor, 0, err
	}
	if len(ids) == 0 {
		return AddressSweepResult{}, next, read, nil
	}
	if _, err := tx.Exec(ctx, updateAddressBatchSQL, ids, keys); err != nil {
		return AddressSweepResult{}, cursor, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AddressSweepResult{}, cursor, 0, err
	}
	if res.Truncated > 0 {
		s.counter.Add(ctx, int64(res.Truncated), s.truncatedOK)
	}
	if res.Dropped > 0 {
		s.counter.Add(ctx, int64(res.Dropped), s.droppedOK)
	}
	return res, next, read, nil
}

// Run sweeps every interval until ctx ends. A failed sweep is logged
// (without an address) and tried again at the next interval.
func (s *AddressSweeper) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		res, err := s.Sweep(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			s.logger.Warn("security signal address sweep failed; it runs again at the next interval",
				"err", err, "truncated", res.Truncated, "dropped", res.Dropped)
		case res.Truncated > 0 || res.Dropped > 0:
			s.logger.Info("security signal address sweep", "truncated", res.Truncated, "dropped", res.Dropped)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
