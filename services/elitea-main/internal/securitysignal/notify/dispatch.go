package notify

// The delivery engine of the notification routes (ADR-0058 decision 9,
// story E5.6b, issue 2671): a poller over COMMITTED ledger rows.
//
// The ledger is the authority. Nothing is notified from inside the ingest
// transaction and no notification is held in memory: a pass reads the
// committed rows it has not looked at, matches each against the routes,
// and writes, in one transaction per page, the bell notifications, their
// delivery rows and the rate counters, and moves its high-water mark. A
// crash before the commit loses nothing (the next pass reads the same rows
// again); a crash after it repeats nothing.
//
//   - The high-water mark is the recorded_at of the newest row a pass has
//     seen (shared 0353, security_signal_notification_cursor). A pass reads
//     from the mark minus an overlap (DefaultOverlap), because recorded_at is
//     the time of the INSERT, not of the commit: a transaction that commits
//     late can make a row visible below the mark. A row read twice is
//     harmless: its delivery row's primary key (route, signal, recipient,
//     channel) is claimed with INSERT ... ON CONFLICT DO NOTHING, and only
//     a claim that inserted sends or counts.
//   - One replica works at a time: every page runs under a transaction
//     advisory lock (pg_try_advisory_xact_lock). A replica that does not get
//     it skips the pass; the delivery key stops a double send even if two
//     passes overlapped anyway.
//   - The cadence is the web push dispatcher's (PollInterval, 5 seconds).
//     RunOnce is one pass, for tests and for the operator's run-now
//     (POST /api/v2/console/background_jobs/console/
//     security_signal_notifications:run), the same code as the loop.
//
// The bell (bell.go), the immediate e-mail (email.go, E5.6c) and the daily
// digest (digest.go, E5.7) deliver here. The e-mail and the digest's
// deliveries are claimed in the page transaction; an e-mail is sent after
// the page committed, and a digest after the digest phase folded the day's
// deliveries into it, never with a transaction open. Web push (E5.8) sends
// from the bell row: its meta names the route's channels, and the web push
// dispatcher (internal/application/webpush) sends only for a route that
// lists web_push. Mobile push (E5.9) is a later story.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Dispatcher defaults.
const (
	// PollInterval is how often the loop runs a pass: the web push
	// dispatcher's cadence.
	PollInterval = 5 * time.Second
	// DefaultOverlap is how far below the high-water mark a pass reads
	// again, for rows whose transaction committed after a later row's.
	DefaultOverlap = time.Minute
	// DefaultBatch bounds the ledger rows of one page (one transaction).
	DefaultBatch = 200
	// maxPages bounds the pages of one pass, so one pass ends.
	maxPages = 50
)

// dispatchLockKey is the advisory lock of the delivery engine: one replica
// works at a time. The value is fixed and unique in this code base (the
// ASCII of "sigbell" in the low bytes).
const dispatchLockKey int64 = 0x0073_6967_6265_6c6c

// DispatchDB is what the dispatcher runs on: a pool.
type DispatchDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// DispatcherConfig builds a Dispatcher.
type DispatcherConfig struct {
	DB DispatchDB
	// Interval between passes: PollInterval when zero.
	Interval time.Duration
	// Overlap below the high-water mark: DefaultOverlap when zero.
	Overlap time.Duration
	// Batch bounds the rows of one page: DefaultBatch when zero.
	Batch int
	// Now is the clock that picks the rate counter's hour, the digest hour
	// a digest delivery waits for and the hour the digest phase folds;
	// nil means time.Now. Tests set it.
	Now func() time.Time
	// Meter receives the delivery counters; nil means the global meter.
	Meter  metric.Meter
	Logger *slog.Logger
	// Mailer sends the email and email_digest channels' messages; nil
	// means this replica claims and sends no e-mail and no digest. A replica that has one claims the e-mail
	// of a signal it reads, also one whose bell another pass delivered, so
	// within the overlap the e-mail is not lost; a signal only passes that
	// claim no e-mail ever read gets none.
	Mailer Mailer
	// ProjectViews answers whether a recipient who does not hold the
	// central security.signals.view holds security.signals.project.view in
	// a signal's project (the recipient scope, scope.go). nil means no such
	// recipient receives anything (the rule fails closed) and is logged at
	// construction; pass DenyProjectViews where that is intended.
	ProjectViews ProjectViews
}

// Dispatcher delivers committed signals to their routes' recipients.
type Dispatcher struct {
	db       DispatchDB
	interval time.Duration
	overlap  time.Duration
	batch    int
	now      func() time.Time
	metrics  dispatchMetrics
	logger   *slog.Logger
	mailer   Mailer
	views    *viewCache
}

// DispatchResult is what one pass did.
type DispatchResult struct {
	// Skipped is true when another replica held the lock: this pass did
	// nothing.
	Skipped bool `json:"skipped"`
	// Examined counts the ledger rows read (a row read again in the overlap
	// counts again).
	Examined int `json:"examined"`
	// Notified counts the bell notifications of a signal written.
	Notified int `json:"notified"`
	// Notices counts the "more signals" notices written.
	Notices int `json:"notices"`
	// Suppressed counts the deliveries over the rate cap: counted, not sent.
	Suppressed int `json:"suppressed"`
	// Email is what the email channel did.
	Email EmailResult `json:"email"`
	// Digest is what the email_digest channel did.
	Digest DigestResult `json:"digest"`
}

func (r *DispatchResult) add(o DispatchResult) {
	r.Examined += o.Examined
	r.Notified += o.Notified
	r.Notices += o.Notices
	r.Suppressed += o.Suppressed
	r.Email.add(o.Email)
	r.Digest.add(o.Digest)
}

// ErrNoDispatchDB refuses a dispatcher with no database.
var ErrNoDispatchDB = errors.New("security signal notification dispatcher needs a database")

// NewDispatcher builds the dispatcher.
func NewDispatcher(cfg DispatcherConfig) (*Dispatcher, error) {
	if cfg.DB == nil {
		return nil, ErrNoDispatchDB
	}
	d := &Dispatcher{db: cfg.DB, interval: cfg.Interval, overlap: cfg.Overlap, batch: cfg.Batch, now: cfg.Now, logger: cfg.Logger, mailer: cfg.Mailer}
	if d.now == nil {
		d.now = time.Now
	}
	d.metrics = newDispatchMetrics(cfg.Meter)
	if d.interval <= 0 {
		d.interval = PollInterval
	}
	if d.overlap <= 0 {
		d.overlap = DefaultOverlap
	}
	if d.batch <= 0 {
		d.batch = DefaultBatch
	}
	if d.logger == nil {
		d.logger = slog.Default()
	}
	if cfg.ProjectViews == nil {
		d.logger.Warn("security signal notification dispatcher has no project view resolver: " +
			"only holders of security.signals.view receive notifications")
	}
	d.views = newViewCache(cfg.ProjectViews, d.logger)
	return d, nil
}

// Run runs a pass every interval until ctx ends. A failed pass is logged and
// retried at the next tick: its transaction rolled back, so nothing was
// half-sent.
func (d *Dispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		if _, err := d.RunOnce(ctx); err != nil && ctx.Err() == nil {
			d.logger.ErrorContext(ctx, "security signal notification pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// position is where a pass reads next: after (at, id) in recorded order.
type position struct {
	at time.Time
	id int64
}

// RunOnce runs one pass: pages of committed ledger rows from the high-water
// mark minus the overlap, until a page comes back short, then the e-mail
// send phase (email.go) over every due e-mail delivery, with no
// transaction open, then the digest phase (digest.go): the due digest
// deliveries folded into one digest per route and recipient, and the due
// digests sent. The send phases run when another replica holds the page
// lock too: their leases keep two replicas from sending one row. They also
// run when the page phase fails, so one row the pages cannot get past
// never holds back the e-mails claimed before it.
func (d *Dispatcher) RunOnce(ctx context.Context) (DispatchResult, error) {
	// The recipient scope's answers hold for one pass (scope.go).
	d.views.reset()
	total, pageErr := d.pages(ctx)
	sent, err := d.sendEmails(ctx)
	d.metrics.recordEmail(sent)
	total.Email.add(sent)
	if err != nil {
		err = fmt.Errorf("security signal e-mail: %w", err)
	}
	digest, digestErr := d.digests(ctx)
	d.metrics.recordDigest(digest)
	total.Digest.add(digest)
	if digestErr != nil {
		digestErr = fmt.Errorf("security signal digest: %w", digestErr)
	}
	return total, errors.Join(pageErr, err, digestErr)
}

func (d *Dispatcher) pages(ctx context.Context) (DispatchResult, error) {
	var (
		total DispatchResult
		from  *position
	)
	for range maxPages {
		page, next, more, err := d.page(ctx, from)
		if err != nil {
			return total, err
		}
		if page.Skipped {
			total.Skipped = true
			return total, nil
		}
		total.add(page)
		if !more {
			return total, nil
		}
		from = &next
	}
	return total, nil
}

var (
	tryLockSQL    = `SELECT pg_try_advisory_xact_lock($1)`
	readCursorSQL = `
SELECT high_water FROM elitea_runtime.security_signal_notification_cursor WHERE id = 1 FOR UPDATE`
	seedCursorSQL = `
INSERT INTO elitea_runtime.security_signal_notification_cursor (id, high_water)
VALUES (1, clock_timestamp()) ON CONFLICT (id) DO NOTHING`
	moveCursorSQL = `
UPDATE elitea_runtime.security_signal_notification_cursor
   SET high_water = greatest(high_water, $1), updated_at = clock_timestamp()
 WHERE id = 1`
	// The committed rows after a position, in recorded order. Epoch link
	// rows are chain records, never signals: they are never notified. The
	// plain recorded_at bound is for the BRIN index of shared 0353, which
	// a row comparison cannot use; the ledger is append-only, so a poll of
	// the newest minutes reads a few block ranges and sorts one page.
	pageSQL = `
SELECT s.id, s.event_id::text, ` + securitysignal.RowProjectSQL("s") + `, s.recorded_at, s.canonical
  FROM elitea_runtime.security_signals AS s
 WHERE s.recorded_at >= $1::timestamptz
   AND (s.recorded_at, s.id) > ($1::timestamptz, $2::bigint)
   AND s.signal_type <> 'chain.epoch_link'
 ORDER BY s.recorded_at, s.id
 LIMIT $3`
)

// committed is one ledger row a page read.
type committed struct {
	id         int64
	eventID    string
	projectID  objectids.ProjectID
	recordedAt time.Time
	canonical  securitysignal.Canonical
}

// page runs one transaction: the lock, the cursor, one page of rows and
// their deliveries. more is true when the page was full.
func (d *Dispatcher) page(ctx context.Context, from *position) (DispatchResult, position, bool, error) {
	var (
		res  DispatchResult
		next position
		more bool
	)
	err := pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		var locked bool
		if err := tx.QueryRow(ctx, tryLockSQL, dispatchLockKey).Scan(&locked); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if !locked {
			res.Skipped = true
			return nil
		}
		highWater, err := readCursor(ctx, tx)
		if err != nil {
			return err
		}
		start := position{at: highWater.Add(-d.overlap)}
		if from != nil {
			start = *from
		}
		rows, err := readPage(ctx, tx, start, highWater, d.batch)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			next = start
			return nil
		}
		w, err := newPageWriter(ctx, tx, d.now().UTC(), d.mailer != nil, d.views)
		if err != nil {
			return err
		}
		for _, row := range rows {
			res.Examined++
			out, err := w.deliver(ctx, row)
			if err != nil {
				return fmt.Errorf("deliver ledger row %d: %w", row.id, err)
			}
			res.add(out)
		}
		last := rows[len(rows)-1]
		next = position{at: last.recordedAt, id: last.id}
		more = len(rows) == d.batch
		if _, err := tx.Exec(ctx, moveCursorSQL, last.recordedAt); err != nil {
			return fmt.Errorf("move the high-water mark: %w", err)
		}
		return nil
	})
	if err != nil {
		return DispatchResult{}, position{}, false, fmt.Errorf("security signal notification page: %w", err)
	}
	d.metrics.record(res)
	d.metrics.recordEmail(res.Email)
	return res, next, more, nil
}

func readCursor(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var at time.Time
	err := tx.QueryRow(ctx, readCursorSQL).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		// Shared 0353 seeds the row; a database that lost it starts from
		// now rather than notify the whole ledger again.
		if _, err := tx.Exec(ctx, seedCursorSQL); err != nil {
			return time.Time{}, fmt.Errorf("seed the high-water mark: %w", err)
		}
		err = tx.QueryRow(ctx, readCursorSQL).Scan(&at)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the high-water mark: %w", err)
	}
	return at, nil
}

// readPage reads one page after from. highWater is the mark before this
// pass: a row at or below it was seen by an earlier pass (the overlap).
func readPage(ctx context.Context, tx pgx.Tx, from position, highWater time.Time, limit int) ([]committed, error) {
	rows, err := tx.Query(ctx, pageSQL, from.at, from.id, limit)
	if err != nil {
		return nil, fmt.Errorf("read the ledger: %w", err)
	}
	type raw struct {
		committed
		body []byte
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (raw, error) {
		var r raw
		err := row.Scan(&r.id, &r.eventID, &r.projectID, &r.recordedAt, &r.body)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the ledger: %w", err)
	}
	out := make([]committed, 0, len(read))
	for _, r := range read {
		if err := json.Unmarshal(r.body, &r.canonical); err != nil {
			// A row that does not decode cannot be matched; it stays in the
			// ledger and the console. It must not stop every later signal.
			// It is logged once, by the pass that first reads it: the
			// overlap reads it again for a minute, and that is no news.
			if r.recordedAt.After(highWater) {
				slog.ErrorContext(ctx, "security signal row does not decode; not notified", "ledger_id", r.id, "err", err)
			}
			r.canonical = securitysignal.Canonical{}
		}
		out = append(out, r.committed)
	}
	return out, nil
}

// pageWriter holds what one page reads once: the routes, each route's
// recipients and the holders of the central view permission.
type pageWriter struct {
	tx pgx.Tx
	// now is the pass's clock: the digest hour a digest delivery waits for
	// is the first one after it.
	now time.Time
	// hour is the rate counters' hour: the whole UTC hour of the pass.
	hour       time.Time
	routes     []Route
	recipients map[objectids.ObjectID][]objectids.UserID
	central    map[objectids.UserID]bool
	// email is true when this replica can send e-mail: only then does it
	// claim the email and email_digest channels' deliveries.
	email bool
	// scope decides whether a recipient without the central view may
	// receive a project's signal (answers cached per pair and pass, scope.go).
	scope recipientScope
}

func newPageWriter(ctx context.Context, tx pgx.Tx, now time.Time, email bool, views *viewCache) (*pageWriter, error) {
	store := NewStore(tx)
	routes, err := store.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	holders, err := store.Recipients(ctx, Recipients{Kind: RecipientPermission, Permission: adminaccess.SecuritySignalsView})
	if err != nil {
		return nil, err
	}
	central := make(map[objectids.UserID]bool, len(holders))
	for _, id := range holders {
		central[id] = true
	}
	return &pageWriter{
		tx: tx, now: now, hour: now.Truncate(time.Hour), routes: routes, recipients: map[objectids.ObjectID][]objectids.UserID{},
		central: central, email: email, scope: recipientScope{views: views, central: central},
	}, nil
}

func (w *pageWriter) recipientsOf(ctx context.Context, route Route) ([]objectids.UserID, error) {
	if ids, ok := w.recipients[route.ID]; ok {
		return ids, nil
	}
	ids, err := NewStore(w.tx).Recipients(ctx, route.Recipients)
	if err != nil {
		return nil, err
	}
	w.recipients[route.ID] = ids
	return ids, nil
}

// rowFacts is what the deliveries of one row read once: the subject, and the
// project's name for the e-mail.
type rowFacts struct {
	subject     *subjectOf
	projectName *string
}

// deliver writes the bell and e-mail deliveries of one committed row.
func (w *pageWriter) deliver(ctx context.Context, row committed) (DispatchResult, error) {
	var res DispatchResult
	sig := row.canonical.Signal
	if sig.Type == "" {
		return res, nil
	}
	view := SignalView{
		Type: sig.Type, Category: sig.Category, Severity: sig.Severity, Confidence: sig.Confidence,
		Origin: sig.Origin, ProjectID: row.projectID,
		Floor: securitysignal.IsFloorType(sig.Type), Derived: sig.Category == securitysignal.DerivedCategory,
	}
	matched := Match(w.routes, view)
	if len(matched) == 0 {
		return res, nil
	}
	once, skip, err := w.onceRuleOf(ctx, row)
	if err != nil || skip {
		return res, err
	}
	var facts rowFacts
	for _, route := range matched {
		ch := w.channelsOf(route)
		if !ch.bell && !ch.email && !ch.digest {
			continue
		}
		users, err := w.recipientsOf(ctx, route)
		if err != nil {
			return res, err
		}
		for _, user := range users {
			// The recipient scope (scope.go): a recipient without the central
			// view gets nothing of a project they may not view, and nothing
			// of the platform partition, on any channel.
			// A signal skipped here leaves no delivery row and is not sent
			// later if the person gains the view (only a re-read within the
			// overlap window might still reach it).
			if !w.scope.allows(ctx, user, row.projectID) {
				continue
			}
			if again, err := w.repeats(ctx, once, route, user, row); err != nil {
				return res, err
			} else if again {
				continue
			}
			if facts.subject == nil {
				name, err := resolveSubject(ctx, w.tx, row.canonical.Actor)
				if err != nil {
					return res, err
				}
				facts.subject = &name
			}
			if ch.email && facts.projectName == nil {
				name, err := projectName(ctx, w.tx, row.projectID)
				if err != nil {
					return res, err
				}
				facts.projectName = &name
			}
			out, err := w.deliverOne(ctx, route, ch, row, view, user, facts)
			if err != nil {
				return res, err
			}
			res.add(out)
		}
	}
	return res, nil
}

const (
	claimDeliverySQL = `
INSERT INTO elitea_runtime.security_signal_notification_deliveries
    (route_id, signal_event_id, recipient_user_id, channel, state)
VALUES ($1, $2::uuid, $3, 'bell', 'sent')
ON CONFLICT ON CONSTRAINT security_signal_notification_deliveries_pkey DO NOTHING`
	// The counter row of the hour, locked: the upsert's no-op update takes
	// the row lock and returns the stored counts.
	counterSQL = `
INSERT INTO elitea_runtime.security_signal_notification_counters
    (route_id, recipient_user_id, hour_start, class)
VALUES ($1, $2, $3, $4)
ON CONFLICT ON CONSTRAINT security_signal_notification_counters_pkey
DO UPDATE SET sent = elitea_runtime.security_signal_notification_counters.sent
RETURNING sent, suppressed, more_notice_sent`
	countSentSQL = `
UPDATE elitea_runtime.security_signal_notification_counters SET sent = sent + 1
 WHERE route_id = $1 AND recipient_user_id = $2 AND hour_start = $3 AND class = $4`
	countNoticeSQL = `
UPDATE elitea_runtime.security_signal_notification_counters SET more_notice_sent = true
 WHERE route_id = $1 AND recipient_user_id = $2 AND hour_start = $3 AND class = $4`
	countSuppressedSQL = `
UPDATE elitea_runtime.security_signal_notification_counters SET suppressed = suppressed + 1
 WHERE route_id = $1 AND recipient_user_id = $2 AND hour_start = $3 AND class = $4`
	markSuppressedSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'suppressed', updated_at = clock_timestamp()
 WHERE route_id = $1 AND signal_event_id = $2::uuid AND recipient_user_id = $3 AND channel = 'bell'`
)

// deliverOne claims the (route, signal, recipient) deliveries of the
// route's bell and email channels and, when a claim is new, applies the
// rate cap once for both: under the cap the notification is written and
// the e-mail left pending for the send phase; over it the e-mail is
// suppressed, and the bell's first delivery over the cap writes the one
// "more signals" notice instead; every later one in the hour is counted as suppressed (the
// signal stays in the ledger, the console and the export). The hour is the
// whole UTC hour of the pass; the counter row is stored, so a pass after a
// restart in the same hour counts on from it. Floor-type signals count in
// their own class.
func (w *pageWriter) deliverOne(ctx context.Context, route Route, ch routeChannels, row committed, view SignalView, user objectids.UserID, facts rowFacts) (DispatchResult, error) {
	var res DispatchResult
	// The digest is outside the rate cap: it is one mail a day, and its
	// pending deliveries are what the cap protects the inbox from.
	if ch.digest {
		claimed, err := claimDigestDelivery(ctx, w.tx, route, row, user, w.now)
		if err != nil {
			return res, err
		}
		if claimed {
			res.Digest.Queued++
		}
	}
	if !ch.bell && !ch.email {
		return res, nil
	}
	subject := *facts.subject
	scope := scopeFor(w.central[user], row.projectID)
	newBell, newEmail := false, false
	if ch.bell {
		tag, err := w.tx.Exec(ctx, claimDeliverySQL, route.ID, row.eventID, user)
		if err != nil {
			return res, fmt.Errorf("claim the delivery: %w", err)
		}
		newBell = tag.RowsAffected() == 1
	}
	// The e-mail is claimed whether or not the bell claim is new: a pass
	// that wrote only the bell (a replica of the previous release during a
	// rolling upgrade) must not cost the recipient the e-mail when the
	// overlap reads the row again.
	if ch.email {
		payload := emailPayloadFor(signalMetaFor(route, row, scope, subject), *facts.projectName, signalTime(row))
		claimed, err := claimEmail(ctx, w.tx, route.ID, row.eventID, user, payload)
		if err != nil {
			return res, err
		}
		newEmail = claimed
	}
	if !newBell && !newEmail {
		return res, nil // delivered by an earlier pass
	}
	hour := w.hour
	class := string(view.Class())
	var (
		sent, suppressed int
		noticeSent       bool
	)
	if err := w.tx.QueryRow(ctx, counterSQL, route.ID, user, hour, class).Scan(&sent, &suppressed, &noticeSent); err != nil {
		return res, fmt.Errorf("read the rate counter: %w", err)
	}
	if ch.bell && !newBell {
		// Only the e-mail is new: the earlier pass counted this delivery
		// with the bell, so it is not counted again. Under the cap it is
		// queued; otherwise it is suppressed for the rate cap, visibly.
		if sent < route.RateCapPerHour {
			res.Email.Queued++
			return res, nil
		}
		if err := suppressEmail(ctx, w.tx, route.ID, row.eventID, user, SuppressedRateCap); err != nil {
			return res, err
		}
		res.Email.suppress(SuppressedRateCap)
		return res, nil
	}
	if sent < route.RateCapPerHour {
		if newBell {
			if err := writeSignalNotification(ctx, w.tx, user, route, row, scope, subject); err != nil {
				return res, err
			}
			res.Notified++
		}
		if newEmail {
			res.Email.Queued++
		}
		if _, err := w.tx.Exec(ctx, countSentSQL, route.ID, user, hour, class); err != nil {
			return res, fmt.Errorf("count the notification: %w", err)
		}
		return res, nil
	}
	// Over the cap: the e-mail is suppressed; the bell gets the hour's one
	// notice, then nothing.
	if newEmail {
		if err := suppressEmail(ctx, w.tx, route.ID, row.eventID, user, SuppressedRateCap); err != nil {
			return res, err
		}
		res.Email.suppress(SuppressedRateCap)
	}
	switch {
	case newBell && !noticeSent:
		if err := writeMoreNotice(ctx, w.tx, user, w.central[user], hour); err != nil {
			return res, err
		}
		if _, err := w.tx.Exec(ctx, countNoticeSQL, route.ID, user, hour, class); err != nil {
			return res, fmt.Errorf("count the notice: %w", err)
		}
		res.Notices++
	default:
		if _, err := w.tx.Exec(ctx, countSuppressedSQL, route.ID, user, hour, class); err != nil {
			return res, fmt.Errorf("count the suppressed delivery: %w", err)
		}
		if newBell {
			if _, err := w.tx.Exec(ctx, markSuppressedSQL, route.ID, row.eventID, user); err != nil {
				return res, fmt.Errorf("mark the suppressed delivery: %w", err)
			}
			res.Suppressed++
		}
	}
	return res, nil
}

// routeChannels is which of this engine's channels one route delivers on
// in this replica.
type routeChannels struct {
	bell, email, digest bool
}

func (w *pageWriter) channelsOf(route Route) routeChannels {
	return routeChannels{
		bell:   slices.Contains(route.Channels, ChannelBell),
		email:  w.email && slices.Contains(route.Channels, ChannelEmail),
		digest: w.email && slices.Contains(route.Channels, ChannelEmailDigest),
	}
}
