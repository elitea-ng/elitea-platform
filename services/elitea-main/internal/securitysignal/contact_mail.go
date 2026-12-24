package securitysignal

// The out-of-band security contact (ADR-0058 decision 2, story E0.15b,
// issue 2641): every floor-type signal is also mailed to the address
// main.securitySignals.securityContact names, so that the one person who
// changed a control is not the only one who hears of it.
//
// Ingest writes one row to elitea_runtime.security_contact_mail_outbox
// (shared 0339) for each NEW ledger row of a floor type, in the transaction
// and savepoint of the row, and only when the contact is set
// (IngesterConfig.ContactMail). A coalesced repeat writes no ledger row, so
// only the first row of a window mails; a summary row of a closed window
// mails nothing. A rolled-back signal leaves no mail row.
//
// ContactMailDispatcher leases due rows (FOR UPDATE SKIP LOCKED, a lease in
// claimed_until), commits, sends one mail per row, and deletes a row only
// after its mail was sent: a mail is sent after the signal committed, off
// the request path, by one replica at a time. A failed send (relay down,
// mail not configured) is logged, counted
// (elitea_security_signal_contact_mail_total{outcome="failed"}) and retried
// when its lease ends, with a growing lease, up to MaxContactMailAttempts;
// then it is dropped and counted as abandoned. A row whose mail went out but
// whose delete failed can be sent twice; a mail is never dropped silently.
// Queuing is best effort and never fails the signal (queueContactMail).
//
// The mail holds no content: the type, the severity, the time, the project
// id, the ledger row id and the event id, and a link to the console. No
// label value, no host name, no user name: the outbox has no column that
// could hold one.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// ErrInvalidSecurityContact refuses a contact that is not one plain
// address; the start stops, naming the variable and the chart key.
var ErrInvalidSecurityContact = errors.New(SecurityContactEnv + " (chart key main.securitySignals.securityContact) must be one plain e-mail address")

// SecurityContactFromEnv reads the security contact: "" when unset or
// empty, the address when it is one plain address, else
// ErrInvalidSecurityContact.
func SecurityContactFromEnv(lookup func(string) (string, bool)) (string, error) {
	if lookup == nil {
		return "", nil
	}
	raw, _ := lookup(SecurityContactEnv)
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	address, err := mail.ParseAddress(v)
	if err != nil || address.Address != v || address.Name != "" {
		return "", ErrInvalidSecurityContact
	}
	return v, nil
}

// ContactMail is one floor-type signal for the security contact.
type ContactMail struct {
	SignalID  int64
	EventID   string
	Type      string
	Severity  Severity
	Time      time.Time
	ProjectID objectids.ProjectID
}

// ContactMailer sends one contact mail.
type ContactMailer interface {
	SendContactMail(ctx context.Context, m ContactMail) error
}

// ContactMailerFunc adapts a function to ContactMailer.
type ContactMailerFunc func(ctx context.Context, m ContactMail) error

// SendContactMail implements ContactMailer.
func (f ContactMailerFunc) SendContactMail(ctx context.Context, m ContactMail) error {
	return f(ctx, m)
}

const queueContactMailSQL = `
INSERT INTO elitea_runtime.security_contact_mail_outbox
    (signal_id, event_id, signal_type, severity, occurred_at, project_id)
VALUES ($1, $2::text::uuid, $3, $4, $5, $6)
ON CONFLICT (signal_id) DO NOTHING`

// queueContactMail writes the mail row of a new ledger row, when the
// contact is set and the type is a floor type. tx is the savepoint of the
// row's append. The write is best effort in a savepoint of its own: a mail
// that cannot be queued (a replica ahead of migration 0339, a constraint) is
// logged and counted, and never fails the signal it belongs to.
func (i *Ingester) queueContactMail(ctx context.Context, tx pgx.Tx, p prepared, row Row, e Entry) error {
	if !i.contactMail || p.in.Summary != nil || p.in.summaryOf != nil || !IsFloorType(e.Signal.Type) {
		return nil
	}
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, queueContactMailSQL, row.ID, row.EventID, e.Signal.Type, string(e.Signal.Severity),
			e.Time.UTC(), e.ProjectID)
		return err
	})
	if err != nil {
		countContactMail(ctx, nil, ContactMailNotQueued, e.Signal.Type)
		if i.logger != nil {
			i.logger.WarnContext(ctx, "security contact mail not queued; the signal is stored",
				"signal_id", row.ID, "signal_type", e.Signal.Type, "err", err)
		}
	}
	return nil
}

// DefaultContactMailBatch is how many rows one dispatcher pass leases.
const DefaultContactMailBatch = 50

// DefaultContactMailInterval is how often the dispatcher runs.
const DefaultContactMailInterval = 10 * time.Second

// MaxContactMailAttempts bounds the sends of one mail; after the last
// failure the row is dropped and counted (outcome abandoned).
const MaxContactMailAttempts = 8

// contactMailLeaseStep is the lease of the first attempt; attempt n leases
// n steps, so retries back off (1, 2, ... 8 minutes; about 36 in all).
const contactMailLeaseStep = time.Minute

// leaseContactMailSQL leases due rows: unleased or with an expired lease,
// and attempts left. The lease is also the retry delay of a failed send.
const leaseContactMailSQL = `
UPDATE elitea_runtime.security_contact_mail_outbox o
   SET attempts = o.attempts + 1,
       claimed_until = clock_timestamp() + make_interval(secs => $2 * (o.attempts + 1))
 WHERE o.id IN (
     SELECT id FROM elitea_runtime.security_contact_mail_outbox
      WHERE (claimed_until IS NULL OR claimed_until <= clock_timestamp())
      ORDER BY id
      LIMIT $1
        FOR UPDATE SKIP LOCKED)
RETURNING o.id, o.attempts, o.signal_id, o.event_id::text, o.signal_type, o.severity, o.occurred_at, o.project_id`

const deleteContactMailSQL = `DELETE FROM elitea_runtime.security_contact_mail_outbox WHERE id = $1`

// Outcomes of elitea_security_signal_contact_mail_total.
const (
	ContactMailSent = "sent"
	// ContactMailFailed: a send failed; the mail is retried.
	ContactMailFailed = "failed"
	// ContactMailAbandoned: the last attempt failed; the mail is dropped.
	ContactMailAbandoned = "abandoned"
	// ContactMailNotQueued: ingest could not queue the mail; the signal is
	// stored.
	ContactMailNotQueued = "not_queued"
)

const metricContactMail = "elitea.security_signal.contact_mail"

var (
	contactMailCounterOnce sync.Once
	contactMailCounter     metric.Int64Counter
)

// countContactMail counts one mail outcome on meter (nil: the global
// meter, whose counter is created once).
func countContactMail(ctx context.Context, meter metric.Meter, outcome, signalType string) {
	var c metric.Int64Counter
	newCounter := func(m metric.Meter) metric.Int64Counter {
		counter, err := m.Int64Counter(metricContactMail,
			metric.WithDescription("Security contact mails of floor-type signals, by outcome (sent, failed, abandoned, not_queued) and signal type."))
		if err != nil {
			return nil
		}
		return counter
	}
	if meter != nil {
		c = newCounter(meter)
	} else {
		contactMailCounterOnce.Do(func() { contactMailCounter = newCounter(otel.Meter("elitea-main")) })
		c = contactMailCounter
	}
	if c == nil {
		return
	}
	c.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("type", signalType)))
}

// ContactMailDispatcher sends the outbox rows to the security contact.
type ContactMailDispatcher struct {
	DB     TxBeginner
	Mailer ContactMailer
	// Batch defaults to DefaultContactMailBatch.
	Batch  int
	Logger *slog.Logger
	// Meter may be nil for the global meter.
	Meter metric.Meter
	// LeaseStep defaults to one minute (tests shorten it).
	LeaseStep time.Duration
}

type leasedContactMail struct {
	id       int64
	attempts int
	mail     ContactMail
}

// Dispatch runs one pass: it leases up to Batch due rows, commits the
// lease, sends each mail, and deletes a row once its mail was sent or its
// last attempt failed. A failed send keeps the row for a retry when its
// lease ends. It answers the mails sent and failed; err is a database
// failure of the lease (then nothing was sent). A cancelled ctx leases
// nothing, so shutdown burns no attempt.
func (d *ContactMailDispatcher) Dispatch(ctx context.Context) (sent, failed int, err error) {
	if d.DB == nil || d.Mailer == nil || ctx.Err() != nil {
		return 0, 0, nil
	}
	batch := d.Batch
	if batch <= 0 {
		batch = DefaultContactMailBatch
	}
	step := d.LeaseStep
	if step <= 0 {
		step = contactMailLeaseStep
	}
	var leased []leasedContactMail
	err = pgx.BeginFunc(ctx, d.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, leaseContactMailSQL, batch, step.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				l        leasedContactMail
				severity string
			)
			if err := rows.Scan(&l.id, &l.attempts, &l.mail.SignalID, &l.mail.EventID, &l.mail.Type, &severity,
				&l.mail.Time, &l.mail.ProjectID); err != nil {
				return err
			}
			l.mail.Severity = Severity(severity)
			leased = append(leased, l)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, 0, fmt.Errorf("lease the security contact mails: %w", err)
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	for _, l := range leased {
		if ctx.Err() != nil {
			// Shutdown: the lease ends and another replica retries.
			break
		}
		sendErr := d.Mailer.SendContactMail(ctx, l.mail)
		if sendErr != nil && l.attempts < MaxContactMailAttempts {
			failed++
			countContactMail(ctx, d.Meter, ContactMailFailed, l.mail.Type)
			// Ids only; the error text of a mail transport names no content.
			logger.WarnContext(ctx, "security contact mail not sent; it is retried",
				"signal_id", l.mail.SignalID, "signal_type", l.mail.Type, "attempt", l.attempts, "err", sendErr)
			continue
		}
		outcome := ContactMailSent
		if sendErr != nil {
			failed++
			outcome = ContactMailAbandoned
			logger.ErrorContext(ctx, "security contact mail dropped after its last attempt",
				"signal_id", l.mail.SignalID, "signal_type", l.mail.Type, "attempts", l.attempts, "err", sendErr)
		} else {
			sent++
		}
		countContactMail(ctx, d.Meter, outcome, l.mail.Type)
		// A failed delete leaves the row to be sent again after its lease:
		// a duplicate mail rather than a lost one.
		if err := pgx.BeginFunc(context.WithoutCancel(ctx), d.DB, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.WithoutCancel(ctx), deleteContactMailSQL, l.id)
			return err
		}); err != nil {
			logger.WarnContext(ctx, "security contact mail row not deleted; it may be sent again", "signal_id", l.mail.SignalID, "err", err)
		}
	}
	return sent, failed, nil
}

// Run dispatches every interval until ctx ends. A failed lease is logged
// and tried again on the next tick.
func (d *ContactMailDispatcher) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultContactMailInterval
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, _, err := d.Dispatch(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "security contact mail pass failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
