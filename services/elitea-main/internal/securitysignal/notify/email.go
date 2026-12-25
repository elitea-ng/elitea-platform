package notify

// The immediate e-mail channel (ADR-0058 decision 9, story E5.6c, issue
// 2672): one e-mail per (route, signal, recipient) of a route that lists
// the email channel.
//
// An e-mail leaves the deployment, so it is never sent from inside a
// transaction, and it is recorded before it is sent:
//
//  1. The page transaction (dispatch.go) claims the e-mail's delivery row
//     with the bell's: state pending, with the fields of the e-mail in
//     payload, built from the same SignalMeta as the bell row
//     (signalMetaFor). The rate cap is decided once per (route, signal,
//     recipient) for both channels, on the shared counters: an e-mail over
//     the cap is suppressed (rate_cap) with the bell's delivery.
//  2. After the pages committed, the send phase leases the due rows
//     (pending to sending, attempts + 1) in a short transaction, sends each
//     with no transaction open, and records the outcome: sent; pending
//     again with a backoff after a transport failure, until
//     MaxEmailAttempts, then failed; suppressed when the deployment has no
//     mail transport (not_configured), is a shadow deployment (shadow:
//     never marked sent) or the recipient has no address (no_address). A
//     failed send never blocks the other deliveries.
//  3. A row still sending after its lease (the replica stopped mid-send) is
//     marked failed and never sent again: the transport may have accepted
//     the message, and a second copy is worse than a missing one, which
//     the console and the bell still show.
//
// The e-mail names no person (mailer.SignalNotice): it says only that a
// person is involved, so an erasure-pending person is never named in it.
// The recipient's address is read when the row is leased, never stored in
// the delivery row; the account delete removes the person's rows
// (erase.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/mail"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	transport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/mailer"
)

// Mailer sends one route e-mail and one route digest. *mailer.Composer
// implements it.
type Mailer interface {
	SendSignalNotice(ctx context.Context, to string, notice mailer.SignalNotice) error
	SendSignalDigest(ctx context.Context, to string, digest mailer.SignalDigest) error
}

// The e-mail send phase.
const (
	// MaxEmailAttempts bounds the sends of one e-mail delivery: after the
	// last failed one the delivery is failed.
	MaxEmailAttempts = 5
	// emailLease is how long one pass holds a row it is sending. The pass
	// renews it just before each send, so it covers one send and the
	// record of its outcome (twice emailSendTimeout), not the whole batch.
	emailLease = 2 * time.Minute
	// emailSendTimeout bounds one send.
	emailSendTimeout = 30 * time.Second
	// emailBatch bounds the rows one pass sends.
	emailBatch = 50
)

// The reasons an e-mail delivery is suppressed (the CHECK of shared 0358).
const (
	SuppressedNotConfigured = "not_configured"
	SuppressedShadow        = "shadow"
	SuppressedNoAddress     = "no_address"
)

// The delivery states of an e-mail row.
const (
	statePending    = "pending"
	stateSent       = "sent"
	stateSuppressed = "suppressed"
	stateFailed     = "failed"
)

// EmailResult is what the e-mail channel did in one pass.
type EmailResult struct {
	// Queued counts the e-mail deliveries claimed (pending).
	Queued int `json:"queued"`
	// Sent counts the e-mails the transport accepted.
	Sent int `json:"sent"`
	// Retried counts the failed sends left pending for a later pass.
	Retried int `json:"retried"`
	// Failed counts the deliveries given up: the attempts bound, or a send
	// interrupted mid-way.
	Failed int `json:"failed"`
	// Suppressed counts the deliveries not sent, by reason.
	Suppressed EmailSuppressed `json:"suppressed"`
}

// EmailSuppressed counts the e-mail deliveries not sent, by reason.
type EmailSuppressed struct {
	RateCap       int `json:"rate_cap"`
	NotConfigured int `json:"not_configured"`
	Shadow        int `json:"shadow"`
	NoAddress     int `json:"no_address"`
}

// byReason is the count of one reason.
func (s *EmailSuppressed) byReason(reason string) *int {
	switch reason {
	case SuppressedRateCap:
		return &s.RateCap
	case SuppressedNotConfigured:
		return &s.NotConfigured
	case SuppressedShadow:
		return &s.Shadow
	default:
		return &s.NoAddress
	}
}

// Of returns the count of one reason.
func (s EmailSuppressed) Of(reason string) int { return *s.byReason(reason) }

func (r *EmailResult) suppress(reason string) { *r.Suppressed.byReason(reason)++ }

func (r *EmailResult) add(o EmailResult) {
	r.Queued += o.Queued
	r.Sent += o.Sent
	r.Retried += o.Retried
	r.Failed += o.Failed
	r.Suppressed.RateCap += o.Suppressed.RateCap
	r.Suppressed.NotConfigured += o.Suppressed.NotConfigured
	r.Suppressed.Shadow += o.Suppressed.Shadow
	r.Suppressed.NoAddress += o.Suppressed.NoAddress
}

// emailPayload is the stored form of mailer.SignalNotice (the delivery
// row's payload). No name, address or user id.
type emailPayload struct {
	EventID    string `json:"event_id"`
	Type       string `json:"type"`
	Category   string `json:"category"`
	Severity   string `json:"severity"`
	Confidence string `json:"confidence,omitempty"`
	// ProjectID is null for a platform signal: the nil GUID is not an id a
	// payload can read back.
	ProjectID      *objectids.ProjectID `json:"project_id"`
	ProjectName    string               `json:"project_name,omitempty"`
	Time           time.Time            `json:"time"`
	ConsoleLink    bool                 `json:"console_link"`
	InvolvesPerson bool                 `json:"involves_person"`
}

// emailPayloadFor builds the e-mail of one recipient from the bell's meta
// of the same recipient.
func emailPayloadFor(meta SignalMeta, projectName string, at time.Time) emailPayload {
	p := emailPayload{
		EventID: meta.SignalID, Type: meta.SignalType, Category: meta.Category, Severity: meta.Severity,
		ProjectName: projectName, Time: at.UTC(), ConsoleLink: meta.Scope == ScopeCentral,
		InvolvesPerson: meta.SubjectRef != "",
	}
	if meta.Confidence != nil {
		p.Confidence = *meta.Confidence
	}
	if meta.ProjectID != nil {
		id := *meta.ProjectID
		p.ProjectID = &id
	}
	return p
}

func (p emailPayload) notice() mailer.SignalNotice {
	var project objectids.ProjectID
	if p.ProjectID != nil {
		project = *p.ProjectID
	}
	return mailer.SignalNotice{
		EventID: p.EventID, Type: p.Type, Category: p.Category, Severity: p.Severity, Confidence: p.Confidence,
		ProjectID: project, ProjectName: p.ProjectName, Time: p.Time, ConsoleLink: p.ConsoleLink,
		InvolvesPerson: p.InvolvesPerson,
	}
}

// signalTime is the signal's own time, or the time it was recorded when the
// canonical time does not parse.
func signalTime(row committed) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, row.canonical.Time); err == nil {
		return at
	}
	return row.recordedAt
}

const (
	projectNameSQL = `SELECT coalesce(p.name, '') FROM centry.project AS p WHERE p.id = $1`
	claimEmailSQL  = `
INSERT INTO elitea_runtime.security_signal_notification_deliveries
    (route_id, signal_event_id, recipient_user_id, channel, state, next_attempt_at, payload)
VALUES ($1, $2::uuid, $3, 'email', 'pending', clock_timestamp(), $4::jsonb)
ON CONFLICT ON CONSTRAINT security_signal_notification_deliveries_pkey DO NOTHING`
	suppressEmailSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'suppressed', suppressed_reason = $4, next_attempt_at = NULL, updated_at = clock_timestamp()
 WHERE route_id = $1 AND signal_event_id = $2::uuid AND recipient_user_id = $3 AND channel = 'email'`
	expireEmailLeasesSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = 'failed', lease_until = NULL, next_attempt_at = NULL, updated_at = clock_timestamp()
 WHERE channel = 'email' AND state = 'sending' AND lease_until < clock_timestamp()`
	// The due rows, leased: one pass sends each. SKIP LOCKED lets two
	// replicas lease different rows; the state move makes a row leased once.
	leaseEmailsSQL = `
WITH due AS (
    SELECT d.route_id, d.signal_event_id, d.recipient_user_id
      FROM elitea_runtime.security_signal_notification_deliveries AS d
     WHERE d.channel = 'email' AND d.state = 'pending' AND d.next_attempt_at <= clock_timestamp()
     ORDER BY d.next_attempt_at
     LIMIT $1
       FOR UPDATE SKIP LOCKED
)
UPDATE elitea_runtime.security_signal_notification_deliveries AS d
   SET state = 'sending', attempts = d.attempts + 1,
       lease_until = clock_timestamp() + make_interval(secs => $2::double precision),
       updated_at = clock_timestamp()
  FROM due
 WHERE d.route_id = due.route_id AND d.signal_event_id = due.signal_event_id
   AND d.recipient_user_id = due.recipient_user_id AND d.channel = 'email'
RETURNING d.route_id, d.signal_event_id::text, d.recipient_user_id, d.attempts, d.payload,
          (SELECT u.email FROM public.auth_core__user AS u WHERE u.id = d.recipient_user_id)`
	// renewEmailLeaseSQL renews the lease of one row just before its send;
	// no row when the lease expired and another pass marked it failed.
	renewEmailLeaseSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET lease_until = clock_timestamp() + make_interval(secs => $4::double precision),
       updated_at = clock_timestamp()
 WHERE route_id = $1 AND signal_event_id = $2::uuid AND recipient_user_id = $3
   AND channel = 'email' AND state = 'sending'`
	recordEmailSQL = `
UPDATE elitea_runtime.security_signal_notification_deliveries
   SET state = $4::text, suppressed_reason = $5::text,
       next_attempt_at = CASE WHEN $4::text = 'pending'
                              THEN clock_timestamp() + make_interval(secs => $6::double precision) END,
       lease_until = NULL, updated_at = clock_timestamp()
 WHERE route_id = $1 AND signal_event_id = $2::uuid AND recipient_user_id = $3
   AND channel = 'email' AND state = 'sending'`
)

// projectName reads the project's name for the e-mail; "" for the platform
// or a project without one.
func projectName(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID) (string, error) {
	if !projectID.Valid() {
		return "", nil
	}
	var name string
	err := tx.QueryRow(ctx, projectNameSQL, projectID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the project's name: %w", err)
	}
	return name, nil
}

// claimEmail claims one e-mail delivery; false when an earlier pass did.
func claimEmail(ctx context.Context, tx pgx.Tx, routeID objectids.ObjectID, eventID string, user objectids.UserID, payload emailPayload) (bool, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return false, fmt.Errorf("encode the e-mail: %w", err)
	}
	tag, err := tx.Exec(ctx, claimEmailSQL, routeID, eventID, user, body)
	if err != nil {
		return false, fmt.Errorf("claim the e-mail delivery: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func suppressEmail(ctx context.Context, tx pgx.Tx, routeID objectids.ObjectID, eventID string, user objectids.UserID, reason string) error {
	if _, err := tx.Exec(ctx, suppressEmailSQL, routeID, eventID, user, reason); err != nil {
		return fmt.Errorf("suppress the e-mail delivery: %w", err)
	}
	return nil
}

// leased is one e-mail delivery a pass holds.
type leased struct {
	routeID  objectids.ObjectID
	eventID  string
	user     objectids.UserID
	attempts int
	payload  []byte
	address  *string
}

// emailBackoff is the wait before the next attempt: 1, 2, 4 and 8 minutes.
func emailBackoff(attempts int) time.Duration {
	return time.Duration(1<<min(max(attempts-1, 0), 6)) * time.Minute
}

// sendEmails is the send phase of one pass. No transaction is open while a
// message is sent. Each row's lease is renewed just before its send, so a
// slow transport late in the batch never sends a row another pass has
// already expired; a row whose outcome cannot be recorded does not stop the
// others (its lease expires and marks it failed).
func (d *Dispatcher) sendEmails(ctx context.Context) (EmailResult, error) {
	var res EmailResult
	if d.mailer == nil {
		return res, nil
	}
	var expired int64
	err := pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, expireEmailLeasesSQL)
		expired = tag.RowsAffected()
		return err
	})
	if err != nil {
		return res, fmt.Errorf("expire the e-mail leases: %w", err)
	}
	res.Failed += int(expired)
	var rows []leased
	err = pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		got, err := tx.Query(ctx, leaseEmailsSQL, emailBatch, emailLease.Seconds())
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(got, func(row pgx.CollectableRow) (leased, error) {
			var l leased
			err := row.Scan(&l.routeID, &l.eventID, &l.user, &l.attempts, &l.payload, &l.address)
			return l, err
		})
		return err
	})
	if err != nil {
		return res, fmt.Errorf("lease the e-mail deliveries: %w", err)
	}
	var errs []error
	for _, l := range rows {
		held, err := d.renewEmailLease(ctx, l)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !held {
			continue // expired and marked failed by another pass
		}
		state, reason := d.sendOne(ctx, l)
		switch state {
		case stateSent:
			res.Sent++
		case stateSuppressed:
			res.suppress(reason)
		case statePending:
			res.Retried++
		default:
			res.Failed++
		}
		backoff := emailBackoff(l.attempts).Seconds()
		var reasonArg *string
		if reason != "" {
			reasonArg = &reason
		}
		// The outcome is recorded with a context of its own: a pass whose
		// context ends after the transport accepted the message must still
		// mark it sent, or the lease expiry would mark it failed.
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), emailSendTimeout)
		err = pgx.BeginFunc(recordCtx, d.db, func(tx pgx.Tx) error {
			_, err := tx.Exec(recordCtx, recordEmailSQL, l.routeID, l.eventID, l.user, state, reasonArg, backoff)
			return err
		})
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("record the e-mail delivery: %w", err))
		}
	}
	return res, errors.Join(errs...)
}

// renewEmailLease renews one leased row's lease; false when the row is no
// longer this pass's.
func (d *Dispatcher) renewEmailLease(ctx context.Context, l leased) (bool, error) {
	var tag pgconn.CommandTag
	err := pgx.BeginFunc(ctx, d.db, func(tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(ctx, renewEmailLeaseSQL, l.routeID, l.eventID, l.user, emailLease.Seconds())
		return err
	})
	if err != nil {
		return false, fmt.Errorf("renew the e-mail lease: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// sendOne sends one leased e-mail and says what to record.
func (d *Dispatcher) sendOne(ctx context.Context, l leased) (state, reason string) {
	address, ok := plainAddress(l.address)
	if !ok {
		return stateSuppressed, SuppressedNoAddress
	}
	var p emailPayload
	if err := json.Unmarshal(l.payload, &p); err != nil {
		d.logger.ErrorContext(ctx, "security signal e-mail payload does not decode; not sent", "err", err)
		return stateFailed, ""
	}
	sendCtx, cancel := context.WithTimeout(ctx, emailSendTimeout)
	err := d.mailer.SendSignalNotice(sendCtx, address, p.notice())
	cancel()
	return d.sendOutcome(ctx, "e-mail", err, l.attempts)
}

// plainAddress is the recipient's address when it is one plain address.
func plainAddress(address *string) (string, bool) {
	if address == nil || *address == "" {
		return "", false
	}
	if parsed, err := mail.ParseAddress(*address); err != nil || parsed.Address != *address {
		return "", false
	}
	return *address, true
}

// sendOutcome says what to record after one send of an e-mail or a digest
// (what names it in the log) that was attempts-th.
func (d *Dispatcher) sendOutcome(ctx context.Context, what string, err error, attempts int) (state, reason string) {
	switch {
	case err == nil:
		return stateSent, ""
	case errors.Is(err, mailer.ErrSuppressed):
		return stateSuppressed, SuppressedShadow
	case errors.Is(err, transport.ErrNotConfigured):
		return stateSuppressed, SuppressedNotConfigured
	case attempts >= MaxEmailAttempts:
		d.logger.WarnContext(ctx, "security signal "+what+" failed; giving up", "attempts", attempts, "err", err)
		return stateFailed, ""
	default:
		d.logger.WarnContext(ctx, "security signal "+what+" failed; retrying", "attempts", attempts, "err", err)
		return statePending, ""
	}
}
