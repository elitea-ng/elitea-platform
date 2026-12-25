package securitysignal

// The reconcile routine (ADR-0058 section 4 "Postgres is the authority",
// story E1.9a, issue 2350).
//
// A gateway signal can be lost between the gateway and the ledger: the
// publisher's buffer was full, NATS was away, the stream refused the publish.
// The gateway also writes the facts to Postgres, and Postgres is the
// authority: a non-pass row of gateway.guardrail_verdicts and a refused row
// of gateway.llm_request_logs each carry the event id of their signal
// (shared migration 0302, E1.1). This routine reads those rows by time,
// anti-joins them to the ledger on the event id, and backfills each missing
// one through ingest with attribution "reconciled". A dropped publish is a
// delay, not a loss.
//
// What a row becomes:
//   - a verdict row: the signal libs/go/guardrailoutcome.MapVerdict gives it,
//     the mapping the gateway's producer uses (a pass, a prompt-injection
//     finding and an unknown detector type give none). The confidence label
//     of the row ("confidence:<level>") picks the detector class, whose
//     declared confidence ingest takes (ADR-0058 decision 1). The locator is
//     not stored, so a reconciled signal has none.
//   - a refused request-log row with error_code rate_limit_error:
//     resource.rate_limited; budget_exceeded: resource.budget_exceeded (the
//     gateway gate's refusals; a provider's own quota answer is
//     insufficient_quota and a provider's 429 is rate_limit_exceeded, which
//     the gateway's producer does not signal either).
//
// Both are built as the gateway's wire value and mapped by the drain's own
// decoder (inputFromWire), so a reconciled signal is the signal the stream
// would have carried, only later, without the labels the row does not keep.
//
// Idempotence. The event id of the backfilled signal is the row's, and ingest
// is idempotent on it: a stream message that arrives after the backfill is a
// duplicate that ingest drops, and a stream message that arrived first makes
// the row a duplicate here. The gateway retries a verdict INSERT whose outcome
// it does not know, so one event id can have two verdict rows: a page keeps
// one input per event id, and a second row in a later page is a duplicate at
// ingest. elitea_security_signals_reconciled_total moves once per signal that
// was new to the ledger (not for a duplicate), after the commit.
//
// Folded refusals (ADR-0058 E1.20b, issue 2653). The gateway folds the
// refusals of one type, reason and key in one second into one message with a
// count, and every refused row of that fold bucket carries the bucket's
// event id. A page therefore keeps one input per event id and gives it the
// number of refused rows that carry the id (refusalGroups) as its count, so
// a lost folded message
// is rebuilt as ONE signal whose window and rule counters move by the
// count: no double count, and the reconciled counter moves once. Rows of
// an overflow bucket (the gateway's key cap) carry several users or
// projects under one id: the rebuilt signal names neither, as the
// gateway's overflow message does not.
//
// Not reconciled: rows with a NULL event id (written before 0302 or under the
// gateway's older column list), rows younger than the grace period (the
// stream normally wins), rows older than the window (the stream's max_age).
//
// One replica at a time: each page runs in its own transaction that first
// takes pg_try_advisory_xact_lock; a replica that does not get it ends its
// round. Pages of two replicas therefore never overlap in time, and each
// page sees what the previous one committed. A request path never waits for
// this routine; an error ends the round and the next interval retries.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

const (
	// DefaultReconcileInterval is how often a round runs.
	DefaultReconcileInterval = time.Minute
	// DefaultReconcileGrace is the age below which a row is left to the
	// stream. The stream delivers in seconds (the publisher's queue, the
	// stream's acknowledgement, the drain's fetch wait of 5 s), and a drain
	// that failed redelivers after 5 s, 10 s, 20 s, 40 s: two minutes let the
	// stream and its first redeliveries win, so reconcile backfills only
	// what the stream did not carry.
	DefaultReconcileGrace = 2 * time.Minute
	// DefaultReconcileOverlap is how far behind the last completed pass a
	// new pass starts. A row's occurred_at is the time of its request, and
	// the gateway writes the row when the request ends, flushed every second
	// (requestlog.FlushInterval), its verdict INSERT retried in the batch
	// (100 ms + 400 ms) and then held for the next batch: a row can appear
	// later than rows younger than it. The overlap covers a streamed answer
	// of up to about ten minutes plus the flush, the retries and the grace
	// (10 min + 1 s + 0.5 s + 2 min, rounded up to 15 min). A row that
	// appears later still (a longer realtime session, a database outage
	// that held the batch) is found by the next full scan.
	DefaultReconcileOverlap = 15 * time.Minute
	// DefaultReconcileFullScanEvery is how often a pass scans the whole
	// window instead of the overlap; the first pass of a process is a full
	// scan. A restart repeats one; ingest idempotence makes it harmless.
	DefaultReconcileFullScanEvery = 6 * time.Hour
	// DefaultReconcilePageSize is the most candidate rows one page (one
	// transaction) reads per source.
	DefaultReconcilePageSize = 200
	// DefaultReconcileMaxRowsPerRound bounds the candidate rows one round
	// reads per source; a pass that is not done continues next round.
	DefaultReconcileMaxRowsPerRound = 2000
)

// A bucket is one second of refusal decisions; a row's occurred_at is its
// request's START, and occurred_at + duration_ms its end, which follows the
// refusal at once. So the rows of one bucket END within seconds of each
// other, while a slow upload can START a row long before its refusal. The
// count query is bounded on occurred_at for the error index:
//
//   - from foldRowSpread before the page's earliest row (keyset order puts
//     a bucket's earliest row in the first page that meets it; a row whose
//     upload took longer than foldRowSpread is the one left out), never
//     before the pass's lower bound;
//   - to foldRowMargin after the latest END among the page's rows of the
//     bucket: every row of the bucket starts before its own end, which is
//     within seconds of the others'.
//
// A bucket whose latest end is past the pass's upper bound (the grace) is
// too young: its rows are left for a later pass, so a count is never taken
// while the bucket's last rows may still be written, and the stream's
// message, which carries the full count, normally wins meanwhile.
const (
	foldRowSpread = 15 * time.Minute
	foldRowMargin = 30 * time.Second
)

// reconcileRefusalGroupsSQL counts the refused rows per event id of a page
// ($3), with occurred_at in [$1, $2], with how many users and projects they
// name and their time range.
const reconcileRefusalGroupsSQL = `
SELECT r.event_id::text, count(*)::bigint, count(DISTINCT COALESCE(r.user_id, '00000000-0000-0000-0000-000000000000'::uuid))::bigint,
       count(DISTINCT COALESCE(r.project_id, '00000000-0000-0000-0000-000000000000'::uuid))::bigint, min(r.occurred_at), max(r.occurred_at)
  FROM gateway.llm_request_logs r
 WHERE r.status >= 400
   AND r.occurred_at >= $1 AND r.occurred_at <= $2
   AND r.event_id = ANY ($3::uuid[])
   AND r.error_code IN ('rate_limit_error', 'budget_exceeded')
 GROUP BY r.event_id`

// refusalGroup is the refused rows of one event id.
type refusalGroup struct {
	count, users, projects int64
	first, last            time.Time
}

// refusalGroups counts the refused rows of each event id of a page whose
// rows all ended by upper (the pass's grace line), within the bounds of
// foldRowSpread and foldRowMargin; young names the event ids whose latest
// end is past upper (left for a later pass).
func refusalGroups(ctx context.Context, tx pgx.Tx, rows []reconcileRow, lower, upper time.Time) (groups map[string]refusalGroup, young map[string]bool, err error) {
	ends := map[string]time.Time{}
	lo := rows[0].at
	for _, row := range rows {
		if end, ok := ends[row.eventID]; !ok || row.end.After(end) {
			ends[row.eventID] = row.end
		}
		lo = minTime(lo, row.at)
	}
	young = map[string]bool{}
	ids := make([]string, 0, len(ends))
	var hi time.Time
	for id, end := range ends {
		if end.After(upper) {
			young[id] = true
			continue
		}
		ids = append(ids, id)
		hi = maxTime(hi, end)
	}
	groups = map[string]refusalGroup{}
	if len(ids) == 0 {
		return groups, young, nil
	}
	q, err := tx.Query(ctx, reconcileRefusalGroupsSQL, maxTime(lower, lo.Add(-foldRowSpread)), hi.Add(foldRowMargin), ids)
	if err != nil {
		return nil, nil, fmt.Errorf("count fold buckets: %w", err)
	}
	for q.Next() {
		var id string
		var g refusalGroup
		if err := q.Scan(&id, &g.count, &g.users, &g.projects, &g.first, &g.last); err != nil {
			q.Close()
			return nil, nil, fmt.Errorf("count fold buckets: %w", err)
		}
		groups[id] = g
	}
	if err := q.Err(); err != nil {
		return nil, nil, fmt.Errorf("count fold buckets: %w", err)
	}
	return groups, young, nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// applyRefusalGroups makes each refusal input stand for its bucket's rows:
// rows of several users or projects (an overflow bucket) name neither, and
// a bucket of more than one row gives its input that count.
func applyRefusalGroups(rows []reconcileRow, groups map[string]refusalGroup) {
	for n := range rows {
		g := groups[rows[n].eventID]
		if g.users > 1 {
			rows[n].userID = objectids.UserID{}
		}
		if g.projects > 1 {
			rows[n].projectID = objectids.ProjectID{}
		}
	}
}

// foldInputs sets the count of each input whose bucket has more than one
// row.
func foldInputs(inputs []Input, groups map[string]refusalGroup) {
	for n := range inputs {
		if g, ok := groups[inputs[n].EventID]; ok && g.count > 1 {
			inputs[n].aggregated = &aggregate{count: g.count, first: g.first, last: g.last}
		}
	}
}

// reconcileLockKey is the advisory lock of one reconcile page ("E1.9a").
const reconcileLockKey int64 = 0x0058_e19a

// The refusal error codes a request-log row is reconciled from, and the
// signal of each (the gateway's resource_signal.go refusalKind).
var reconcileRefusals = map[string]struct{ typ, disposition, detector string }{
	"rate_limit_error": {"resource.rate_limited", guardrailoutcome.DispositionThrottled, guardrailoutcome.AdmissionRateLimit},
	"budget_exceeded":  {"resource.budget_exceeded", guardrailoutcome.DispositionBlocked, guardrailoutcome.AdmissionBudget},
}

// The two sources.
const (
	reconcileSourceVerdicts = "verdicts"
	reconcileSourceRefusals = "refusals"
)

// The candidate queries ($6 of the verdict query is guardrailoutcome.Pass,
// bound, never spelled): by time through the tables' own indexes
// (idx_guardrail_verdicts_time; idx_llm_request_logs_errors, partial on
// status >= 400), keyset-paged on (occurred_at, id), bounded by the window
// and the grace, anti-joined to the ledger's unique event_id (both columns
// are uuid: no cast). Epoch link rows are chain records with random ids;
// they are left out like every ledger reader does.
//
// Deletion (ADR-0058 decision 7). A row of a deleted project (shared 0309's
// security_signal_project_deleted, the rule the scheduler's project pass
// deletes the partition by) is not rebuilt: the gateway keeps its rows to
// their own retention, and a rebuilt signal would start the deleted
// project's partition again. A row whose user no longer exists
// (public.auth_core__user, the account the erasure path deletes) is rebuilt
// without the person: ingest would otherwise create a new subject mapping
// for an erased user id.
const (
	reconcileVerdictQuery = `
SELECT v.id, v.occurred_at, v.event_id::text, COALESCE(v.project_id, '00000000-0000-0000-0000-000000000000'::uuid),
       CASE WHEN EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = v.user_id) THEN v.user_id ELSE '00000000-0000-0000-0000-000000000000'::uuid END,
       COALESCE(v.execution_id, ''), v.route, v.stage, v.detector_type, v.outcome, v.labels
  FROM gateway.guardrail_verdicts v
 WHERE v.occurred_at >= $1 AND v.occurred_at < $2
   AND (v.occurred_at, v.id) > ($3, $4)
   AND v.event_id IS NOT NULL
   AND v.outcome <> $6
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals s
                    WHERE s.event_id = v.event_id AND s.signal_type <> 'chain.epoch_link')
   AND (v.project_id IS NULL OR NOT elitea_runtime.security_signal_project_deleted(v.project_id::text))
 ORDER BY v.occurred_at, v.id
 LIMIT $5`
	reconcileRefusalQuery = `
SELECT r.id, r.occurred_at, r.event_id::text, COALESCE(r.project_id, '00000000-0000-0000-0000-000000000000'::uuid),
       CASE WHEN EXISTS (SELECT 1 FROM public.auth_core__user u WHERE u.id = r.user_id) THEN r.user_id ELSE '00000000-0000-0000-0000-000000000000'::uuid END,
       COALESCE(r.execution_id, ''), r.route, r.error_code, COALESCE(r.duration_ms, 0)
  FROM gateway.llm_request_logs r
 WHERE r.status >= 400
   AND r.occurred_at >= $1 AND r.occurred_at < $2
   AND (r.occurred_at, r.id) > ($3, $4)
   AND r.event_id IS NOT NULL
   AND r.error_code IN ('rate_limit_error', 'budget_exceeded')
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signals s
                    WHERE s.event_id = r.event_id AND s.signal_type <> 'chain.epoch_link')
   AND (r.project_id IS NULL OR NOT elitea_runtime.security_signal_project_deleted(r.project_id::text))
 ORDER BY r.occurred_at, r.id
 LIMIT $5`
)

// reconcileRow is one candidate row of either source.
type reconcileRow struct {
	id          int64
	at          time.Time
	eventID     string
	projectID   objectids.ProjectID
	userID      objectids.UserID
	executionID string
	route       string
	// A verdict row.
	stage, detectorType, outcome string
	labels                       []string
	// A request-log row, and when its request ended (occurred_at +
	// duration_ms).
	errorCode string
	end       time.Time
}

// reconcileCursor is the scan state of one source in this replica.
type reconcileCursor struct {
	// at and id are the keyset position of the pass in progress.
	at time.Time
	id int64
	// scanning is true while a pass is in progress.
	scanning bool
	// full marks the pass in progress as a full scan; passStart is when it
	// began.
	full      bool
	passStart time.Time
	// hwm is the upper bound of the last completed pass.
	hwm time.Time
	// lastFull is when the last completed full scan began.
	lastFull time.Time
}

// ReconcileConfig builds a Reconciler.
type ReconcileConfig struct {
	DB       TxBeginner
	Ingester DrainIngester
	// Window is the stream's max_age (ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE);
	// zero means DefaultGatewaySignalMaxAge.
	Window time.Duration
	// Grace, Overlap, FullScanEvery, PageSize and MaxRowsPerRound default to
	// the constants.
	Grace           time.Duration
	Overlap         time.Duration
	FullScanEvery   time.Duration
	PageSize        int
	MaxRowsPerRound int
	// Metrics receive the reconciled count; nil means the ingester's.
	Metrics *SignalMetrics
	Logger  *slog.Logger
	Now     func() time.Time
}

// Reconciler backfills the gateway signals the stream did not deliver. One
// per process; Run and RunOnce are not safe for concurrent use.
type Reconciler struct {
	cfg     ReconcileConfig
	cursors map[string]*reconcileCursor
	// windowRaised: this process stored (or found) the
	// reconcile_window_shortened signal of its window (reconcile_window.go).
	windowRaised bool
	// storeOffLogged: the skip of a round for the store switch was logged
	// (once per off period).
	storeOffLogged bool
}

// ReconcileRound is the result of one round.
type ReconcileRound struct {
	// Ran is false when another replica held the lock at the first page, or
	// Main cannot ingest a gateway signal now (no digest key).
	Ran bool
	// Read is the number of candidate rows read; Backfilled the signals new
	// to the ledger; Duplicates the candidates ingest already held (a stream
	// message that arrived meanwhile, a folded signal, a repeated verdict
	// row); Skipped the rows that give no signal or that ingest refused for
	// good.
	Read, Backfilled, Duplicates, Skipped int
}

func (r *ReconcileRound) add(o ReconcileRound) {
	r.Read += o.Read
	r.Backfilled += o.Backfilled
	r.Duplicates += o.Duplicates
	r.Skipped += o.Skipped
}

// errReconcileLocked ends a round: another replica is reconciling.
var errReconcileLocked = errors.New("another replica holds the reconcile lock")

// errReconcileMainFault ends a round without advancing: Main cannot ingest
// (the digest key went away, the severity overrides are unread).
var errReconcileMainFault = errors.New("elitea-main cannot ingest gateway signals now")

// NewReconciler builds the routine.
func NewReconciler(cfg ReconcileConfig) (*Reconciler, error) {
	if cfg.DB == nil || cfg.Ingester == nil {
		return nil, errors.New("security signal reconcile: a database and an ingester are required")
	}
	if cfg.Window <= 0 {
		cfg.Window = DefaultGatewaySignalMaxAge
	}
	if cfg.Grace <= 0 {
		cfg.Grace = DefaultReconcileGrace
	}
	if cfg.Overlap <= 0 {
		cfg.Overlap = DefaultReconcileOverlap
	}
	if cfg.FullScanEvery <= 0 {
		cfg.FullScanEvery = DefaultReconcileFullScanEvery
	}
	if cfg.PageSize <= 0 {
		cfg.PageSize = DefaultReconcilePageSize
	}
	if cfg.MaxRowsPerRound <= 0 {
		cfg.MaxRowsPerRound = DefaultReconcileMaxRowsPerRound
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Metrics == nil {
		if src, ok := cfg.Ingester.(interface{ Metrics() *SignalMetrics }); ok {
			cfg.Metrics = src.Metrics()
		}
	}
	if cfg.Metrics == nil {
		return nil, errors.New("security signal reconcile: no metrics to count reconciled signals on")
	}
	return &Reconciler{cfg: cfg, cursors: map[string]*reconcileCursor{
		reconcileSourceVerdicts: {}, reconcileSourceRefusals: {},
	}}, nil
}

// Run runs a round at once (the full scan at process start), then every
// interval, until ctx ends. A failed round is logged and the wait doubles,
// up to ten intervals; a round that backfilled anything is logged with the
// count.
func (r *Reconciler) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultReconcileInterval
	}
	wait := interval
	for {
		round, err := r.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			wait = min(wait*2, 10*interval)
			r.cfg.Logger.Warn("security signal reconcile: round failed; retrying with backoff",
				"err", err, "backfilled", round.Backfilled, "retry_in", wait.String())
		default:
			wait = interval
			if round.Backfilled > 0 {
				r.cfg.Logger.Info("security signal reconcile: backfilled gateway signals the stream did not deliver",
					"backfilled", round.Backfilled, "read", round.Read, "duplicates", round.Duplicates)
			}
		}
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

// RunOnce runs one round over both sources.
func (r *Reconciler) RunOnce(ctx context.Context) (ReconcileRound, error) {
	var out ReconcileRound
	if !r.cfg.Ingester.DigestKeyReady() {
		return out, nil
	}
	if off, ok := r.cfg.Ingester.(interface{ StoreDisabled() bool }); ok && off.StoreDisabled() {
		// The store switch is off: every gateway signal would be refused
		// and counted again each round. Nothing is read; a row still inside
		// the window when the switch is on again is rebuilt then.
		if !r.storeOffLogged {
			r.storeOffLogged = true
			r.cfg.Logger.Info("security signal reconcile: skipped while the signal store is switched off")
		}
		return out, nil
	}
	r.storeOffLogged = false
	// A window shorter than 7 days is a detection-weakening change: raised
	// once per window value (E1.9b). A failure never stops the round; the
	// next round tries again.
	if err := r.raiseWindowShortened(ctx); err != nil && ctx.Err() == nil {
		r.cfg.Logger.Warn("security signal reconcile: the shortened-window signal is not stored yet; retrying next round",
			"err", err, "window", r.cfg.Window.String())
	}
	now := r.cfg.Now()
	for _, source := range []string{reconcileSourceVerdicts, reconcileSourceRefusals} {
		got, err := r.scan(ctx, source, now)
		out.add(got)
		switch {
		case errors.Is(err, errReconcileLocked):
			return out, nil
		case errors.Is(err, errReconcileMainFault):
			// Every signal would be refused now (no digest key, unread
			// severity overrides); the page is read again next round.
			r.cfg.Logger.Info("security signal reconcile: round deferred; elitea-main cannot ingest gateway signals yet", "source", source)
			out.Ran = true
			return out, nil
		case err != nil:
			out.Ran = true
			return out, fmt.Errorf("%s: %w", source, err)
		}
		out.Ran = true
	}
	return out, nil
}

// begin positions a source's cursor for this round: a new pass starts at
// the window's start (a full scan) or at the last pass's upper bound less
// the overlap.
func (r *Reconciler) begin(c *reconcileCursor, now, lower time.Time) {
	if !c.scanning {
		start, full := c.hwm.Add(-r.cfg.Overlap), false
		if c.hwm.IsZero() || c.lastFull.IsZero() || now.Sub(c.lastFull) >= r.cfg.FullScanEvery {
			start, full = lower, true
		}
		c.at, c.id, c.scanning, c.full, c.passStart = start, 0, true, full, now
	}
	if c.at.Before(lower) {
		c.at, c.id = lower, 0
	}
}

// scan reads and backfills one source's pages for this round.
func (r *Reconciler) scan(ctx context.Context, source string, now time.Time) (ReconcileRound, error) {
	var out ReconcileRound
	c := r.cursors[source]
	lower, upper := now.Add(-r.cfg.Window), now.Add(-r.cfg.Grace)
	r.begin(c, now, lower)
	for budget := r.cfg.MaxRowsPerRound; budget > 0; {
		page, last, n, err := r.page(ctx, source, c, lower, upper)
		out.add(page)
		if err != nil {
			return out, err
		}
		if n > 0 {
			c.at, c.id = last.at, last.id
		}
		if n < r.cfg.PageSize {
			// The pass reached the grace bound.
			c.scanning, c.hwm = false, upper
			if c.full {
				c.lastFull = c.passStart
			}
			return out, nil
		}
		budget -= n
	}
	return out, nil
}

// page runs one page of a source in its own transaction: the lock, the
// candidate rows, their ingest, the commit. It returns the page's counts,
// the last row read and the number of rows read.
func (r *Reconciler) page(ctx context.Context, source string, c *reconcileCursor, lower, upper time.Time) (ReconcileRound, reconcileRow, int, error) {
	var out ReconcileRound
	tx, err := r.cfg.DB.Begin(ctx)
	if err != nil {
		return out, reconcileRow{}, 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, reconcileLockKey).Scan(&locked); err != nil {
		return out, reconcileRow{}, 0, fmt.Errorf("advisory lock: %w", err)
	}
	if !locked {
		return out, reconcileRow{}, 0, errReconcileLocked
	}
	rows, err := r.read(ctx, tx, source, c, lower, upper)
	if err != nil {
		return out, reconcileRow{}, 0, err
	}
	if len(rows) == 0 {
		return out, reconcileRow{}, 0, nil
	}
	out.Read = len(rows)
	last := rows[len(rows)-1]
	var groups map[string]refusalGroup
	candidates := rows
	if source == reconcileSourceRefusals {
		var young map[string]bool
		if groups, young, err = refusalGroups(ctx, tx, rows, lower, upper); err != nil {
			return out, reconcileRow{}, 0, err
		}
		if len(young) > 0 {
			candidates = make([]reconcileRow, 0, len(rows))
			for _, row := range rows {
				if young[row.eventID] {
					out.Skipped++
					continue
				}
				candidates = append(candidates, row)
			}
		}
		applyRefusalGroups(candidates, groups)
	}
	inputs, skipped := reconcileInputs(source, candidates)
	foldInputs(inputs, groups)
	inputs, folded, err := r.dropFolded(ctx, tx, inputs)
	if err != nil {
		return out, reconcileRow{}, 0, err
	}
	out.Skipped += skipped
	out.Duplicates = folded
	if len(inputs) == 0 {
		return out, last, len(rows), nil
	}
	ictx, counts := WithDeferredCounts(ctx, r.cfg.Metrics)
	results, err := r.cfg.Ingester.IngestBatch(ictx, tx, inputs)
	if err != nil {
		counts.Discard()
		if storageRefused(err) {
			// The database refused a row for its data: ingest each signal
			// in its own transaction so the one it refuses cannot hold back
			// the rest.
			_ = tx.Rollback(context.WithoutCancel(ctx))
			single, serr := r.oneByOne(ctx, inputs)
			out.add(single)
			return out, last, len(rows), serr
		}
		return out, reconcileRow{}, 0, fmt.Errorf("ingest: %w", err)
	}
	tally, err := r.settle(inputs, results)
	if err != nil {
		counts.Discard()
		return out, reconcileRow{}, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		counts.Discard()
		return out, reconcileRow{}, 0, fmt.Errorf("commit: %w", err)
	}
	counts.Commit()
	r.cfg.Metrics.AddReconciled(int64(tally.Backfilled))
	out.Backfilled, out.Duplicates, out.Skipped = tally.Backfilled, out.Duplicates+tally.Duplicates, out.Skipped+tally.Skipped
	return out, last, len(rows), nil
}

// settle tallies a page's ingest results. A refusal that every signal
// would meet now (no digest key, unread severity overrides) ends the round
// so the page is read again later; a permanent refusal of one signal is
// logged and skipped; any other per-signal failure ends the round.
func (r *Reconciler) settle(inputs []Input, results []BatchResult) (ReconcileRound, error) {
	var out ReconcileRound
	for n, res := range results {
		if res.Err == nil {
			if res.Outcome.Duplicate {
				out.Duplicates++
			} else {
				out.Backfilled++
			}
			continue
		}
		var re *RejectError
		if !errors.As(res.Err, &re) {
			return out, fmt.Errorf("ingest %s: %w", inputs[n].EventID, res.Err)
		}
		if re.Reason == ReasonKeyMissing || re.Reason == ReasonSeverityOverrides {
			return out, errReconcileMainFault
		}
		if re.Reason != ReasonCategoryDisabled && re.Reason != ReasonStoreDisabled {
			// A switched-off category or store is the administrator's or
			// operator's choice, raised when it was made; it is skipped
			// without a log line per row.
			r.cfg.Logger.Warn("security signal reconcile: signal refused by ingest; skipped",
				"event_id", inputs[n].EventID, "type", inputs[n].Type, "reason", re.Reason)
		}
		out.Skipped++
	}
	return out, nil
}

// oneByOne ingests each input in its own locked transaction (after the
// database refused a page's batch for the data of one row).
func (r *Reconciler) oneByOne(ctx context.Context, inputs []Input) (ReconcileRound, error) {
	var out ReconcileRound
	for _, in := range inputs {
		got, err := r.single(ctx, in)
		out.add(got)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (r *Reconciler) single(ctx context.Context, in Input) (ReconcileRound, error) {
	tx, err := r.cfg.DB.Begin(ctx)
	if err != nil {
		return ReconcileRound{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, reconcileLockKey).Scan(&locked); err != nil {
		return ReconcileRound{}, fmt.Errorf("advisory lock: %w", err)
	}
	if !locked {
		return ReconcileRound{}, errReconcileLocked
	}
	ictx, counts := WithDeferredCounts(ctx, r.cfg.Metrics)
	results, err := r.cfg.Ingester.IngestBatch(ictx, tx, []Input{in})
	if err != nil {
		counts.Discard()
		if storageRefused(err) {
			r.cfg.Logger.Warn("security signal reconcile: the database refused the signal's row; skipped",
				"event_id", in.EventID, "sqlstate", sqlState(err))
			return ReconcileRound{Skipped: 1}, nil
		}
		return ReconcileRound{}, fmt.Errorf("ingest: %w", err)
	}
	tally, err := r.settle([]Input{in}, results)
	if err != nil {
		counts.Discard()
		return ReconcileRound{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		counts.Discard()
		return ReconcileRound{}, fmt.Errorf("commit: %w", err)
	}
	counts.Commit()
	r.cfg.Metrics.AddReconciled(int64(tally.Backfilled))
	return tally, nil
}

// reconcileFoldedSQL picks the inputs a coalescing window already stands
// for. A signal folded into a window has no ledger row under its own event
// id, and a window keeps at most 20 folded ids, so an event id that is not in
// the ledger may still have been ingested: ingesting it again would count it
// twice in the window, or, once the window closed, store it as a standalone
// row. Every gateway type coalesces (60 s windows), so an input is dropped
// when a window of its type and project holds its event id or spans its
// event time (first_seen and last_seen are event times, and a fold widens
// them). The cost: a lost signal whose time falls inside a window of the
// same type and project, from another key, is not rebuilt; reconcile errs
// towards a missed backfill, never a double count.
const reconcileFoldedSQL = `
SELECT c.n
  FROM unnest($1::uuid[], $2::text[], $3::text[], $4::timestamptz[]) WITH ORDINALITY AS c(event_id, signal_type, project_id, at, n)
 WHERE EXISTS (SELECT 1 FROM elitea_runtime.security_signal_windows w
                WHERE w.partition = c.project_id
                  AND w.signal_type = c.signal_type
                  AND (w.first_event_id = c.event_id OR c.event_id = ANY (w.folded_event_ids)
                       OR c.at BETWEEN w.first_seen AND w.last_seen))`

// dropFolded removes the inputs a coalescing window already stands for and
// returns how many it removed.
func (r *Reconciler) dropFolded(ctx context.Context, tx pgx.Tx, inputs []Input) ([]Input, int, error) {
	if len(inputs) == 0 {
		return inputs, 0, nil
	}
	ids, types, projects, times := make([]string, len(inputs)), make([]string, len(inputs)), make([]string, len(inputs)), make([]time.Time, len(inputs))
	for n, in := range inputs {
		ids[n], types[n], projects[n], times[n] = in.EventID, in.Type, PartitionFor(in.ProjectID), in.Time
	}
	rows, err := tx.Query(ctx, reconcileFoldedSQL, ids, types, projects, times)
	if err != nil {
		return nil, 0, fmt.Errorf("read coalescing windows: %w", err)
	}
	folded, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, 0, fmt.Errorf("read coalescing windows: %w", err)
	}
	if len(folded) == 0 {
		return inputs, 0, nil
	}
	drop := make(map[int64]bool, len(folded))
	for _, n := range folded {
		drop[n] = true
	}
	kept := inputs[:0:0]
	for n, in := range inputs {
		if !drop[int64(n+1)] {
			kept = append(kept, in)
		}
	}
	return kept, len(inputs) - len(kept), nil
}

// read returns a page of candidate rows of a source.
func (r *Reconciler) read(ctx context.Context, tx pgx.Tx, source string, c *reconcileCursor, lower, upper time.Time) ([]reconcileRow, error) {
	query, args := reconcileVerdictQuery, []any{lower, upper, c.at, c.id, r.cfg.PageSize, guardrailoutcome.Pass}
	if source == reconcileSourceRefusals {
		query, args = reconcileRefusalQuery, args[:5]
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (reconcileRow, error) {
		var x reconcileRow
		if source == reconcileSourceVerdicts {
			err := row.Scan(&x.id, &x.at, &x.eventID, &x.projectID, &x.userID, &x.executionID, &x.route,
				&x.stage, &x.detectorType, &x.outcome, &x.labels)
			return x, err
		}
		var durationMs int64
		err := row.Scan(&x.id, &x.at, &x.eventID, &x.projectID, &x.userID, &x.executionID, &x.route, &x.errorCode, &durationMs)
		x.end = x.at.Add(time.Duration(max(durationMs, 0)) * time.Millisecond)
		return x, err
	})
}

// reconcileInputs maps a page's rows to ingest inputs, one per event id,
// and counts the rows that give no signal.
func reconcileInputs(source string, rows []reconcileRow) ([]Input, int) {
	seen := make(map[string]bool, len(rows))
	inputs := make([]Input, 0, len(rows))
	skipped := 0
	for _, row := range rows {
		if seen[row.eventID] {
			// A verdict INSERT retried after an unknown outcome: the same
			// fact twice.
			continue
		}
		seen[row.eventID] = true
		in, ok := reconcileInput(source, row)
		if !ok {
			skipped++
			continue
		}
		inputs = append(inputs, in)
	}
	return inputs, skipped
}

// reconcileInput is the signal of one row, and false when it gives none.
func reconcileInput(source string, row reconcileRow) (Input, bool) {
	var w gatewayWire
	var ok bool
	if source == reconcileSourceVerdicts {
		w, ok = verdictWire(row)
	} else {
		w, ok = refusalWire(row)
	}
	if !ok {
		return Input{}, false
	}
	in, err := inputFromWire(GatewayRoutedSubject(w.Type), row.eventID, w)
	if err != nil {
		return Input{}, false
	}
	in.Attribution = AttributionReconciled
	return in, true
}

// baseWire is the wire value of a row's common facts.
func baseWire(row reconcileRow) gatewayWire {
	w := gatewayWire{
		V: GatewaySignalWireVersion, EventID: row.eventID, Time: row.at, Origin: OriginServer,
		ExecutionID: row.executionID, Route: row.route,
	}
	if row.projectID.Valid() {
		w.ProjectID = row.projectID
	}
	if row.userID.Valid() {
		w.UserID = row.userID
	}
	return w
}

// verdictWire is the wire value the gateway's verdict producer would have
// published for a stored verdict row (guardrail_signal.go verdictSignal):
// the shared mapping, the class's declared confidence, the row's labels.
func verdictWire(row reconcileRow) (gatewayWire, bool) {
	m, ok := guardrailoutcome.MapVerdict(row.detectorType, row.labels, row.outcome)
	if !ok {
		return gatewayWire{}, false
	}
	w := baseWire(row)
	w.Type, w.Disposition = m.Type, m.Disposition
	if !guardrailoutcome.IsErrorOutcome(row.outcome) {
		if typ, origin, role, attack := reconciledPromptAttack(row.labels); attack {
			if origin == OriginClientAttested {
				// Kept out of the reconcile path (ADR-0058 E9.11b): an
				// attested injection is typed live only, from the request
				// the desktop signed, and a lost one (a notify-only lead)
				// is not backfilled.
				return gatewayWire{}, false
			}
			// The same table as MapVerdict's (one function): the origin and
			// the actor role of the gateway's signal.
			w.Type, w.Origin = typ, origin
			if role == guardrailoutcome.ActorAffected {
				w.ActorRole = role
			}
		}
	}
	if c, ok := guardrailoutcome.DetectorConfidence(m.Detector); ok {
		w.Confidence = c
	}
	w.Detector = &gatewayWireDetector{Component: guardrailoutcome.SignalComponent, Name: m.Detector, Type: row.detectorType}
	w.Labels = reconcileLabels(row.labels)
	if row.stage == "input" || row.stage == "output" {
		w.Stage = row.stage
	}
	return w, true
}

// refusalWire is the wire value the gateway's refusal producer would have
// published for a refused request-log row (resource_signal.go
// refusalSignal), without the labels the row does not keep.
func refusalWire(row reconcileRow) (gatewayWire, bool) {
	k, ok := reconcileRefusals[row.errorCode]
	if !ok {
		return gatewayWire{}, false
	}
	w := baseWire(row)
	w.Type, w.Disposition, w.Stage = k.typ, k.disposition, "admission"
	if c, ok := guardrailoutcome.RefusalConfidence(guardrailoutcome.AdmissionComponent, k.detector); ok {
		w.Confidence = c
	}
	w.Detector = &gatewayWireDetector{Component: guardrailoutcome.AdmissionComponent, Name: k.detector, Type: k.detector}
	return w, true
}

// reconcileLabels is the row's labels that fit a signal, as the gateway
// keeps them (signalLabels): each a label of the grammar, the confidence
// label first, at most 14, leaving room for the stage and route labels.
func reconcileLabels(labels []string) []string {
	limit := maxLabels - 2
	var first, rest []string
	for _, l := range labels {
		name, ok := Name(l)
		if !ok {
			continue
		}
		if guardrailoutcome.LeadingLabel(name) {
			first = append(first, name)
			continue
		}
		rest = append(rest, name)
	}
	out := append(first, rest...)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// reconciledPromptAttack is the typing of a stored verdict row that reports
// a prompt attack (a detector of the prompt_injection slot, or a finding
// labelled prompt_injection): the gateway's table, read from the row's
// origin:<server|client> and found_in:<kind> labels, which the gateway wrote
// into the row from the verified assembler and the honoured part kinds
// (libs/go/guardrailoutcome.PromptAttack, ADR-0058 E1.6b, issue 2647). So a
// reconciled prompt attack is the signal the stream would have carried:
// content.prompt_injection with the actor affected when the attack was only
// in untrusted content of a trusted request, content.jailbreak with the actor
// as subject otherwise, origin client when no trusted assembler built the
// request. The row keeps no provenance, so a reconciled injection names no
// source and no digest (it counts toward no injection_source group). A row
// without an origin label was written by a gateway that published nothing
// for it: ok is false and reconcile backfills nothing (issue 2350's rule:
// backfill only what the stream dropped). ok is also false for a row that
// does not report a prompt attack.
func reconciledPromptAttack(labels []string) (signalType, origin, actorRole string, ok bool) {
	if !guardrailoutcome.IsPromptAttack(labels) {
		return "", "", "", false
	}
	return guardrailoutcome.PromptAttack(labels)
}
