package securitysignal

// The out-of-band security contact (ADR-0058 decision 2, story E0.15b,
// issue 2641): every floor-type signal is also mailed to the address
// main.securitySignals.securityContact names, so that the one person who
// changed a control is not the only one who hears of it.
//
// Ingest writes one row to elitea_runtime.security_contact_mail_outbox
// (shared 0330) for each NEW ledger row of a floor type, in the transaction
// and savepoint of the row, and only when the contact is set
// (IngesterConfig.ContactMail). A coalesced repeat writes no ledger row, so
// only the first row of a window mails; a summary row of a closed window
// mails nothing. A rolled-back signal leaves no mail row.
//
// DispatchContactMail claims rows with one DELETE ... FOR UPDATE SKIP LOCKED
// statement, commits, and only then sends one mail per row: a mail is sent
// after the signal committed, off the request path, at most once across
// replicas. A failed send is logged and counted
// (elitea_security_signal_contact_mail_total{outcome="failed"}), never
// retried, and never fails anything else.
//
// The mail holds no content: the type, the severity, the time, the project
// id, the ledger row id and the event id, and a link to the console. No
// label value, no host name, no user name: the outbox has no column that
// could hold one.

import (
	"context"
	"errors"
	"fmt"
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
	ProjectID int64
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
// row's append.
func (i *Ingester) queueContactMail(ctx context.Context, tx pgx.Tx, p prepared, row Row, e Entry) error {
	if !i.contactMail || p.in.Summary != nil || p.in.summaryOf != nil || !IsFloorType(e.Signal.Type) {
		return nil
	}
	if _, err := tx.Exec(ctx, queueContactMailSQL, row.ID, row.EventID, e.Signal.Type, string(e.Signal.Severity),
		e.Time.UTC(), e.ProjectID); err != nil {
		return fmt.Errorf("%w: queue the security contact mail: %w", ErrAppendFailed, err)
	}
	return nil
}

// DefaultContactMailBatch is how many rows one dispatcher pass claims.
const DefaultContactMailBatch = 50

// DefaultContactMailInterval is how often the dispatcher runs.
const DefaultContactMailInterval = 10 * time.Second

const claimContactMailSQL = `
DELETE FROM elitea_runtime.security_contact_mail_outbox
 WHERE id IN (
     SELECT id FROM elitea_runtime.security_contact_mail_outbox
      ORDER BY id
      LIMIT $1
        FOR UPDATE SKIP LOCKED)
RETURNING signal_id, event_id::text, signal_type, severity, occurred_at, project_id`

// Outcomes of elitea_security_signal_contact_mail_total.
const (
	ContactMailSent   = "sent"
	ContactMailFailed = "failed"
)

const metricContactMail = "elitea.security_signal.contact_mail"

// ContactMailDispatcher sends the claimed rows to the security contact.
type ContactMailDispatcher struct {
	DB     TxBeginner
	Mailer ContactMailer
	// Batch defaults to DefaultContactMailBatch.
	Batch  int
	Logger *slog.Logger
	// Meter may be nil for the global meter.
	Meter metric.Meter

	counterOnce sync.Once
	counter     metric.Int64Counter
}

// Dispatch runs one pass: it claims up to Batch rows, commits the claim,
// and sends each. It answers the rows sent and failed; err is a database
// failure of the claim (then nothing was claimed).
func (d *ContactMailDispatcher) Dispatch(ctx context.Context) (sent, failed int, err error) {
	if d.DB == nil || d.Mailer == nil {
		return 0, 0, nil
	}
	batch := d.Batch
	if batch <= 0 {
		batch = DefaultContactMailBatch
	}
	var claimed []ContactMail
	err = pgx.BeginFunc(ctx, d.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, claimContactMailSQL, batch)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				m        ContactMail
				severity string
			)
			if err := rows.Scan(&m.SignalID, &m.EventID, &m.Type, &severity, &m.Time, &m.ProjectID); err != nil {
				return err
			}
			m.Severity = Severity(severity)
			claimed = append(claimed, m)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, 0, fmt.Errorf("claim the security contact mails: %w", err)
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	for _, m := range claimed {
		if err := d.Mailer.SendContactMail(ctx, m); err != nil {
			failed++
			d.count(ctx, ContactMailFailed, m.Type)
			// Ids only; the error text of a mail transport names no content.
			logger.WarnContext(ctx, "security contact mail not sent; it is not retried",
				"signal_id", m.SignalID, "signal_type", m.Type, "err", err)
			continue
		}
		sent++
		d.count(ctx, ContactMailSent, m.Type)
	}
	return sent, failed, nil
}

func (d *ContactMailDispatcher) count(ctx context.Context, outcome, signalType string) {
	d.counterOnce.Do(func() {
		meter := d.Meter
		if meter == nil {
			meter = otel.Meter("elitea-main")
		}
		if c, err := meter.Int64Counter(metricContactMail,
			metric.WithDescription("Security contact mails of floor-type signals, by outcome (sent, failed) and signal type.")); err == nil {
			d.counter = c
		}
	})
	if d.counter == nil {
		return
	}
	d.counter.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("type", signalType)))
}

// Run dispatches every interval until ctx ends. A failed claim is logged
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
