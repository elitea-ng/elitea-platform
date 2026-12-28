package notify

// The daily digest channel (ADR-0058 decision 9, story E5.7, issue 2409):
// one e-mail a day per (route, recipient) of a route that lists the
// email_digest channel, with the counts of the signals the route matched
// since the last digest, by severity and by type, and a link to the
// console. No signal id, no project, no person, no label value.
//
//  1. The page transaction (dispatch.go) claims one delivery row per
//     (route, signal, recipient) of the channel, state pending_digest, with
//     next_attempt_at at the route's next digest hour (digest_hour_utc,
//     shared 0372, 08:00 UTC by default) after the pass's clock, and the
//     signal's type and severity in payload. The digest is outside the
//     route's rate cap: it is one mail a day, and its pending deliveries are
//     what the cap protects the inbox from.
//  2. The digest phase, after the pages and the e-mails, folds the due
//     deliveries: in ONE transaction, under the page lock so that no page
//     claims while it folds, it marks every due delivery of a (route,
//     recipient) digested and records one digest row (shared 0372,
//     security_signal_notification_digests) per (route, recipient, hour of
//     the pass), with the counts as payload. A route with no due delivery
//     records nothing: an empty digest is never sent.
//  3. The digests are then sent as the immediate e-mails are (email.go): a
//     lease per row, the send with no transaction open, the outcome
//     recorded after it; a refused send is retried with the same backoff,
//     a send interrupted mid-way is failed and never sent again. That is a
//     deliberate choice, the e-mail's: the transport may have accepted the
//     message before the stop, and a second copy is worse than a missing
//     one. The day's counts are not mailed again, but every signal stays
//     in the ledger, the console and the bell. Shadow and not_configured
//     suppress a digest for good, for the same reason as an e-mail.
//
// At fold time the route and the person are checked as they are then: a
// route disabled or no longer listing email_digest suppresses its due
// deliveries (route_changed), and so does a person who no longer resolves
// as its recipient (not_recipient), so a person whose access was revoked
// is not told what arrived since.
//
// The recipient scope (scope.go) is applied again to each signal of the
// digest: a signal the person may no longer see (their project view was
// revoked, or they lost the central view) is dropped from the digest and
// its delivery suppressed (not_recipient); a digest with no signal left is
// not recorded or sent. The fold is where a digest's content is decided
// (its payload is counts only), and the send follows it in the same pass.
//
// The fold also deletes the finished digests and digest deliveries older
// than DigestRetentionDays.
//
// The clock of steps 1 and 2 is the dispatcher's (DispatcherConfig.Now),
// so a test advances a day. The digest row is unique per (route,
// recipient, hour): a second fold in the same hour finds nothing due, and
// even a delivery that became due late (a replica's clock behind) cannot
// add a second digest that hour; it waits for the next hour's.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The digest phase.
const (
	// digestFoldPairs bounds the (route, recipient) pairs one pass folds;
	// the rest fold in the next pass.
	digestFoldPairs = 200
	// digestBatch bounds the digests one pass sends.
	digestBatch = 50
	// DigestRetentionDays is how long a finished digest, and a digest
	// delivery that was folded or suppressed, is kept.
	DigestRetentionDays = 30
)

// The reasons a digest delivery is suppressed at fold time (shared 0372).
const (
	SuppressedRouteChanged = "route_changed"
	SuppressedNotRecipient = "not_recipient"
)

// DigestResult is what the email_digest channel did in one pass.
type DigestResult struct {
	// Queued counts the digest deliveries claimed (pending_digest).
	Queued int `json:"queued"`
	// Digested counts the deliveries folded into a digest.
	Digested int `json:"digested"`
	// Digests counts the digests recorded.
	Digests int `json:"digests"`
	// Sent counts the digests the transport accepted.
	Sent int `json:"sent"`
	// Retried counts the failed sends left pending for a later pass.
	Retried int `json:"retried"`
	// Failed counts the digests given up.
	Failed int `json:"failed"`
	// Suppressed counts the digests not sent, by reason (never rate_cap),
	// and the digest deliveries suppressed at fold time (route_changed,
	// not_recipient).
	Suppressed DigestSuppressed `json:"suppressed"`
	// Pruned counts the digests and digest deliveries deleted by the
	// retention.
	Pruned int `json:"pruned"`
}

// DigestSuppressed counts what the digest channel did not send, by reason.
type DigestSuppressed struct {
	NotConfigured int `json:"not_configured"`
	Shadow        int `json:"shadow"`
	NoAddress     int `json:"no_address"`
	RouteChanged  int `json:"route_changed"`
	NotRecipient  int `json:"not_recipient"`
}

func (s *DigestSuppressed) byReason(reason string) *int {
	switch reason {
	case SuppressedNotConfigured:
		return &s.NotConfigured
	case SuppressedShadow:
		return &s.Shadow
	case SuppressedRouteChanged:
		return &s.RouteChanged
	case SuppressedNotRecipient:
		return &s.NotRecipient
	default:
		return &s.NoAddress
	}
}

// Of returns the count of one reason.
func (s DigestSuppressed) Of(reason string) int { return *s.byReason(reason) }

func (r *DigestResult) add(o DigestResult) {
	r.Queued += o.Queued
	r.Digested += o.Digested
	r.Digests += o.Digests
	r.Sent += o.Sent
	r.Retried += o.Retried
	r.Failed += o.Failed
	r.Pruned += o.Pruned
	r.Suppressed.NotConfigured += o.Suppressed.NotConfigured
	r.Suppressed.Shadow += o.Suppressed.Shadow
	r.Suppressed.NoAddress += o.Suppressed.NoAddress
	r.Suppressed.RouteChanged += o.Suppressed.RouteChanged
	r.Suppressed.NotRecipient += o.Suppressed.NotRecipient
}

// NextDigestAt is the first digest hour of a route strictly after now: the
// same day's when it is still to come, else the next day's.
func NextDigestAt(now time.Time, hourUTC int) time.Time {
	now = now.UTC()
	at := time.Date(now.Year(), now.Month(), now.Day(), hourUTC, 0, 0, 0, time.UTC)
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at
}

// digestItem is the stored form of one digest delivery: the signal's type
// and severity, and nothing else.
type digestItem struct {
	Type     string `json:"type"`
	Severity string `json:"severity"`
}

// digestPayload is the stored form of mailer.SignalDigest (the digest row's
// payload): counts only.
type digestPayload struct {
	Total       int            `json:"total"`
	BySeverity  map[string]int `json:"by_severity"`
	ByType      map[string]int `json:"by_type"`
	OtherTypes  int            `json:"other_types"`
	ConsoleLink bool           `json:"console_link"`
}

// digestOf counts the items of one (route, recipient). Types beyond
// mailer.MaxDigestTypes, the least frequent, count as other types.
func digestOf(items []digestItem, consoleLink bool) digestPayload {
	p := digestPayload{BySeverity: map[string]int{}, ByType: map[string]int{}, ConsoleLink: consoleLink}
	byType := map[string]int{}
	for _, it := range items {
		p.Total++
		p.BySeverity[it.Severity]++
		if it.Type == "" {
			p.OtherTypes++ // a delivery whose payload named no type
			continue
		}
		byType[it.Type]++
	}
	for _, c := range sortedCounts(byType) {
		if len(p.ByType) < mailer.MaxDigestTypes {
			p.ByType[c.Name] = c.Count
		} else {
			p.OtherTypes += c.Count
		}
	}
	return p
}

// sortedCounts orders counts by count, the largest first, then by name.
func sortedCounts(m map[string]int) []mailer.DigestCount {
	out := make([]mailer.DigestCount, 0, len(m))
	for name, n := range m {
		out = append(out, mailer.DigestCount{Name: name, Count: n})
	}
	slices.SortFunc(out, func(a, b mailer.DigestCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	return out
}

func (p digestPayload) digest() mailer.SignalDigest {
	d := mailer.SignalDigest{Total: p.Total, OtherTypes: p.OtherTypes, ConsoleLink: p.ConsoleLink, ByType: sortedCounts(p.ByType)}
	// The most severe first.
	for _, s := range []securitysignal.Severity{
		securitysignal.SeverityCritical, securitysignal.SeverityHigh, securitysignal.SeverityMedium,
		securitysignal.SeverityLow, securitysignal.SeverityInfo,
	} {
		if n := p.BySeverity[string(s)]; n > 0 {
			d.BySeverity = append(d.BySeverity, mailer.DigestCount{Name: string(s), Count: n})
		}
	}
	return d
}

const (
	claimDigestSQL = `
INSERT INTO elitea_runtime.security_signal_notification_deliveries
    (route_id, signal_event_id, recipient_user_id, channel, state, next_attempt_at, payload)
VALUES ($1, $2::uuid, $3, 'email_digest', 'pending_digest', $4, $5::jsonb)
ON CONFLICT ON CONSTRAINT security_signal_notification_deliveries_pkey DO NOTHING`
	// The due deliveries of at most $2 (route, recipient) pairs, marked
	// digested in the fold's transaction.
	foldDigestSQL = `
WITH pairs AS (
    SELECT DISTINCT d.route_id, d.recipient_user_id
      FROM elitea_runtime.security_signal_notification_deliveries AS d
     WHERE d.channel = 'email_digest' AND d.state = 'pending_digest' AND d.next_attempt_at <= $1
     ORDER BY 1, 2
     LIMIT $2
)
UPDATE elitea_runtime.security_signal_notification_deliveries AS d
   SET state = 'digested', next_attempt_at = NULL, updated_at = clock_timestamp()
  FROM pairs
 WHERE d.route_id = pairs.route_id AND d.recipient_user_id = pairs.recipient_user_id
   AND d.channel = 'email_digest' AND d.state = 'pending_digest' AND d.next_attempt_at <= $1
RETURNING d.route_id, d.recipient_user_id, d.signal_event_id::text, d.payload`
	// The due deliveries of a pair that gets no digest, suppressed.
	suppressDigestSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'suppressed', suppressed_reason = $4, next_attempt_at = NULL, updated_at = clock_timestamp()
 WHERE route_id = $1 AND recipient_user_id = $2 AND channel = 'email_digest'
   AND signal_event_id = ANY($3::uuid[])`
	// The digests, and the finished digest deliveries, past the retention.
	pruneDigestsSQL = `
DELETE FROM elitea_runtime.security_signal_notification_digests
 WHERE created_at < clock_timestamp() - make_interval(days => $1)
   AND state IN ('sent', 'suppressed', 'failed')`
	pruneDigestDeliveriesSQL = `
DELETE FROM elitea_runtime.security_signal_notification_deliveries
 WHERE channel = 'email_digest' AND state IN ('digested', 'suppressed')
   AND created_at < clock_timestamp() - make_interval(days => $1)`
	// A pair whose digest of this hour is already recorded waits for the
	// next hour's.
	deferDigestSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'pending_digest', next_attempt_at = $4, updated_at = clock_timestamp()
 WHERE route_id = $1 AND recipient_user_id = $2 AND channel = 'email_digest'
   AND signal_event_id = ANY($3::uuid[])`
	insertDigestSQL = `
INSERT INTO elitea_runtime.security_signal_notification_digests
    (route_id, recipient_user_id, digest_at, state, next_attempt_at, payload)
VALUES ($1, $2, $3, 'pending', clock_timestamp(), $4::jsonb)
ON CONFLICT ON CONSTRAINT security_signal_notification_digests_once DO NOTHING`
	expireDigestLeasesSQL = `
UPDATE elitea_runtime.security_signal_notification_digests
   SET state = 'failed', lease_until = NULL, next_attempt_at = NULL, updated_at = clock_timestamp()
 WHERE state = 'sending' AND lease_until < clock_timestamp()`
	leaseDigestsSQL = `
WITH due AS (
    SELECT g.id FROM elitea_runtime.security_signal_notification_digests AS g
     WHERE g.state = 'pending' AND g.next_attempt_at <= clock_timestamp()
     ORDER BY g.next_attempt_at
     LIMIT $1
       FOR UPDATE SKIP LOCKED
)
UPDATE elitea_runtime.security_signal_notification_digests AS g
   SET state = 'sending', attempts = g.attempts + 1,
       lease_until = clock_timestamp() + make_interval(secs => $2::double precision),
       updated_at = clock_timestamp()
  FROM due
 WHERE g.id = due.id
RETURNING g.id, g.attempts, g.payload,
          (SELECT u.email FROM public.auth_core__user AS u WHERE u.id = g.recipient_user_id)`
	renewDigestLeaseSQL = `
UPDATE elitea_runtime.security_signal_notification_digests
   SET lease_until = clock_timestamp() + make_interval(secs => $2::double precision),
       updated_at = clock_timestamp()
 WHERE id = $1 AND state = 'sending'`
	recordDigestSQL = `
UPDATE elitea_runtime.security_signal_notification_digests
   SET state = $2::text, suppressed_reason = $3::text,
       next_attempt_at = CASE WHEN $2::text = 'pending'
                              THEN clock_timestamp() + make_interval(secs => $4::double precision) END,
       lease_until = NULL, updated_at = clock_timestamp()
 WHERE id = $1 AND state = 'sending'`
)

// claimDigestDelivery claims the digest delivery of one (route, signal,
// recipient), due at the route's next digest hour; false when an earlier
// pass did.
func claimDigestDelivery(ctx context.Context, tx pgx.Tx, route Route, row committed, user objectids.UserID, now time.Time) (bool, error) {
	sig := row.canonical.Signal
	body, err := json.Marshal(digestItem{Type: sig.Type, Severity: string(sig.Severity)})
	if err != nil {
		return false, fmt.Errorf("encode the digest delivery: %w", err)
	}
	tag, err := tx.Exec(ctx, claimDigestSQL, route.ID, row.eventID, user, NextDigestAt(now, route.DigestHour()), body)
	if err != nil {
		return false, fmt.Errorf("claim the digest delivery: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// digests is the digest phase of one pass: the fold, then the sends.
func (d *Dispatcher) digests(ctx context.Context) (DigestResult, error) {
	if d.mailer == nil {
		return DigestResult{}, nil
	}
	res, foldErr := d.foldDigests(ctx)
	sent, sendErr := d.sendDigests(ctx)
	res.add(sent)
	return res, errors.Join(foldErr, sendErr)
}

// digestPairKey names a pair: one route and one person.
type digestPairKey struct {
	route objectids.ObjectID
	user  objectids.UserID
}

// digestPair is the due deliveries of one (route, recipient).
type digestPair struct {
	route  objectids.ObjectID
	user   objectids.UserID
	events []string
	items  []digestItem
}

// foldDigests records one digest per (route, recipient) with due
// deliveries, and marks them digested, in one transaction under the page
// lock. A pass that does not get the lock folds nothing; the next does.
func (d *Dispatcher) foldDigests(ctx context.Context) (DigestResult, error) {
	var res DigestResult
	now := d.now().UTC()
	hour := now.Truncate(time.Hour)
	err := pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		res = DigestResult{}
		var locked bool
		if err := tx.QueryRow(ctx, tryLockSQL, dispatchLockKey).Scan(&locked); err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if !locked {
			return nil
		}
		for _, prune := range []string{pruneDigestsSQL, pruneDigestDeliveriesSQL} {
			tag, err := tx.Exec(ctx, prune, DigestRetentionDays)
			if err != nil {
				return fmt.Errorf("prune the digests: %w", err)
			}
			res.Pruned += int(tag.RowsAffected())
		}
		pairs, err := dueDigestPairs(ctx, tx, now)
		if err != nil || len(pairs) == 0 {
			return err
		}
		store := NewStore(tx)
		holders, err := store.Recipients(ctx, Recipients{Kind: RecipientPermission, Permission: adminaccess.SecuritySignalsView})
		if err != nil {
			return err
		}
		routes, err := store.ListRoutes(ctx)
		if err != nil {
			return err
		}
		recipients := map[objectids.ObjectID][]objectids.UserID{}
		central := map[objectids.UserID]bool{}
		for _, u := range holders {
			central[u] = true
		}
		scope := recipientScope{views: d.views, central: central}
		// The projects of every due signal of a recipient without the
		// central view, in one read.
		projects, err := digestProjects(ctx, tx, pairs, central)
		if err != nil {
			return err
		}
		for _, p := range pairs {
			// The route and the person are checked as they are now, not as
			// they were when the deliveries were claimed: a route disabled
			// or taken off email_digest, and a person who no longer
			// resolves as its recipient, get no digest.
			reason, err := digestRefusal(ctx, store, routes, recipients, p)
			if err != nil {
				return err
			}
			if reason != "" {
				if _, err := tx.Exec(ctx, suppressDigestSQL, p.route, p.user, p.events, reason); err != nil {
					return fmt.Errorf("suppress the digest deliveries: %w", err)
				}
				*res.Suppressed.byReason(reason) += len(p.events)
				continue
			}
			// The recipient scope, as it is now, for each signal.
			if dropped := scopeDigestPair(ctx, scope, projects, p); len(dropped) > 0 {
				if _, err := tx.Exec(ctx, suppressDigestSQL, p.route, p.user, dropped, SuppressedNotRecipient); err != nil {
					return fmt.Errorf("suppress the digest deliveries: %w", err)
				}
				res.Suppressed.NotRecipient += len(dropped)
			}
			if len(p.events) == 0 {
				continue
			}
			body, err := json.Marshal(digestOf(p.items, slices.Contains(holders, p.user)))
			if err != nil {
				return fmt.Errorf("encode the digest: %w", err)
			}
			tag, err := tx.Exec(ctx, insertDigestSQL, p.route, p.user, hour, body)
			if err != nil {
				return fmt.Errorf("record the digest: %w", err)
			}
			if tag.RowsAffected() == 1 {
				res.Digests++
				res.Digested += len(p.items)
				continue
			}
			if _, err := tx.Exec(ctx, deferDigestSQL, p.route, p.user, p.events, hour.Add(time.Hour)); err != nil {
				return fmt.Errorf("defer the digest deliveries: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return DigestResult{}, fmt.Errorf("fold the digests: %w", err)
	}
	return res, nil
}

// digestRefusal is why a pair gets no digest now, or "": its route is gone,
// disabled or no longer lists email_digest (route_changed), or the person
// no longer resolves as the route's recipient (not_recipient).
func digestRefusal(ctx context.Context, store *Store, routes []Route, recipients map[objectids.ObjectID][]objectids.UserID, p *digestPair) (string, error) {
	i := slices.IndexFunc(routes, func(r Route) bool { return r.ID == p.route })
	if i < 0 || !routes[i].Enabled || !slices.Contains(routes[i].Channels, ChannelEmailDigest) {
		return SuppressedRouteChanged, nil
	}
	users, ok := recipients[p.route]
	if !ok {
		var err error
		if users, err = store.Recipients(ctx, routes[i].Recipients); err != nil {
			return "", err
		}
		recipients[p.route] = users
	}
	if !slices.Contains(users, p.user) {
		return SuppressedNotRecipient, nil
	}
	return "", nil
}

var digestProjectsSQL = `
SELECT s.event_id::text, ` + securitysignal.RowProjectSQL("s") + `
  FROM elitea_runtime.security_signals AS s
 WHERE s.event_id = ANY($1::uuid[])
   AND s.signal_type <> 'chain.epoch_link'`

// digestProjects reads the project of every due signal of a pair whose
// recipient does not hold the central view (the others are not checked).
func digestProjects(ctx context.Context, tx pgx.Tx, pairs []*digestPair, central map[objectids.UserID]bool) (map[string]objectids.ProjectID, error) {
	var events []string
	for _, p := range pairs {
		if !central[p.user] {
			events = append(events, p.events...)
		}
	}
	out := map[string]objectids.ProjectID{}
	if len(events) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, digestProjectsSQL, events)
	if err != nil {
		return nil, fmt.Errorf("read the digest signals' projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			event   string
			project objectids.ProjectID
		)
		if err := rows.Scan(&event, &project); err != nil {
			return nil, fmt.Errorf("read the digest signals' projects: %w", err)
		}
		out[event] = project
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the digest signals' projects: %w", err)
	}
	return out, nil
}

// scopeDigestPair keeps in p the signals its recipient may still receive
// (recipientScope.allows over the signal's project) and answers the event
// ids it dropped. A signal no longer in the ledger has no project to check
// and is dropped for a recipient without the central view.
func scopeDigestPair(ctx context.Context, scope recipientScope, projects map[string]objectids.ProjectID, p *digestPair) []string {
	if scope.central[p.user] {
		return nil
	}
	var (
		dropped []string
		events  []string
		items   []digestItem
	)
	for i, event := range p.events {
		project, ok := projects[event]
		if !ok || !scope.allows(ctx, p.user, project) {
			dropped = append(dropped, event)
			continue
		}
		events = append(events, event)
		items = append(items, p.items[i])
	}
	p.events, p.items = events, items
	return dropped
}

func dueDigestPairs(ctx context.Context, tx pgx.Tx, now time.Time) ([]*digestPair, error) {
	rows, err := tx.Query(ctx, foldDigestSQL, now, digestFoldPairs)
	if err != nil {
		return nil, fmt.Errorf("read the due digest deliveries: %w", err)
	}
	defer rows.Close()
	byPair := map[digestPairKey]*digestPair{}
	var pairs []*digestPair
	for rows.Next() {
		var (
			route objectids.ObjectID
			user  objectids.UserID
			event string
			body  []byte
		)
		if err := rows.Scan(&route, &user, &event, &body); err != nil {
			return nil, fmt.Errorf("read the due digest deliveries: %w", err)
		}
		var it digestItem
		// A delivery whose payload does not decode, or does not name a
		// severity, is counted as info under the type it names, if any:
		// the digest still says something arrived.
		if err := json.Unmarshal(body, &it); err != nil {
			it = digestItem{}
		}
		if !securitysignal.Severity(it.Severity).Valid() {
			it.Severity = string(securitysignal.SeverityInfo)
		}
		key := digestPairKey{route: route, user: user}
		p, ok := byPair[key]
		if !ok {
			p = &digestPair{route: route, user: user}
			byPair[key] = p
			pairs = append(pairs, p)
		}
		p.events = append(p.events, event)
		p.items = append(p.items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the due digest deliveries: %w", err)
	}
	return pairs, nil
}

// leasedDigest is one digest a pass holds.
type leasedDigest struct {
	id       objectids.ObjectID
	attempts int
	payload  []byte
	address  *string
}

// sendDigests sends the due digests with no transaction open, as
// sendEmails sends the e-mails.
func (d *Dispatcher) sendDigests(ctx context.Context) (DigestResult, error) {
	var res DigestResult
	var expired int64
	err := pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, expireDigestLeasesSQL)
		expired = tag.RowsAffected()
		return err
	})
	if err != nil {
		return res, fmt.Errorf("expire the digest leases: %w", err)
	}
	res.Failed += int(expired)
	var rows []leasedDigest
	err = pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		got, err := tx.Query(ctx, leaseDigestsSQL, digestBatch, emailLease.Seconds())
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(got, func(row pgx.CollectableRow) (leasedDigest, error) {
			var l leasedDigest
			err := row.Scan(&l.id, &l.attempts, &l.payload, &l.address)
			return l, err
		})
		return err
	})
	if err != nil {
		return res, fmt.Errorf("lease the digests: %w", err)
	}
	var errs []error
	for _, l := range rows {
		var tag pgconn.CommandTag
		err := pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
			var err error
			tag, err = tx.Exec(ctx, renewDigestLeaseSQL, l.id, emailLease.Seconds())
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("renew the digest lease: %w", err))
			continue
		}
		if tag.RowsAffected() != 1 {
			continue // expired and marked failed by another pass
		}
		state, reason := d.sendDigest(ctx, l)
		switch state {
		case stateSent:
			res.Sent++
		case stateSuppressed:
			*res.Suppressed.byReason(reason)++
		case statePending:
			res.Retried++
		default:
			res.Failed++
		}
		var reasonArg *string
		if reason != "" {
			reasonArg = &reason
		}
		// Recorded with a context of its own, as an e-mail's outcome is.
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), emailSendTimeout)
		err = pgx.BeginFunc(recordCtx, d.db, func(tx pgx.Tx) error {
			_, err := tx.Exec(recordCtx, recordDigestSQL, l.id, state, reasonArg, emailBackoff(l.attempts).Seconds())
			return err
		})
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("record the digest: %w", err))
		}
	}
	return res, errors.Join(errs...)
}

// sendDigest sends one leased digest and says what to record.
func (d *Dispatcher) sendDigest(ctx context.Context, l leasedDigest) (state, reason string) {
	address, ok := plainAddress(l.address)
	if !ok {
		return stateSuppressed, SuppressedNoAddress
	}
	var p digestPayload
	if err := json.Unmarshal(l.payload, &p); err != nil {
		d.logger.ErrorContext(ctx, "security signal digest payload does not decode; not sent", "err", err)
		return stateFailed, ""
	}
	sendCtx, cancel := context.WithTimeout(ctx, emailSendTimeout)
	err := d.mailer.SendSignalDigest(sendCtx, address, p.digest())
	cancel()
	return d.sendOutcome(ctx, "digest", err, l.attempts)
}
