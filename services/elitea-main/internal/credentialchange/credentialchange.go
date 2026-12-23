// Package credentialchange announces that a provider credential changed
// (issue #3515). The LLM gateway keeps the secret of a provider credential
// row in a per-replica cache for up to GATEWAY_CREDENTIAL_CACHE_TTL. When
// elitea-main changes or deletes such a row, or changes a project vault that
// such a row names, it publishes one content-free event on
// natsconn.CredentialChangeSubject. The gateway drops the matching entries,
// so the change applies on the next request.
//
// DELIVERY. Core NATS, at most once, after the write committed. A lost event
// costs at most one cache TTL: the TTL stays the backstop. A publish never
// fails the write that caused it; a failure is logged by class and counted.
//
// CONTENT. An event names a project and, for a row, its configuration id. It
// never carries a secret value, a secret name or a field value
// (natsconn.CredentialChange).
package credentialchange

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Notifier announces credential changes. Every method is called after the
// write committed, never blocks on the network for long, and never fails the
// caller. A nil Notifier is valid and announces nothing.
type Notifier interface {
	// RowChanged announces that one ai_credentials row of ownerProjectID
	// changed or was deleted. configurationID is the row's
	// COALESCE(uuid::text, id::text).
	RowChanged(ctx context.Context, ownerProjectID int64, configurationID string)
	// VaultChanged announces that the secret vault of ownerProjectID changed
	// or was removed.
	VaultChanged(ctx context.Context, ownerProjectID int64)
	// ModelsChanged announces that a model row of ownerProjectID, or a
	// routing rule (ownerProjectID is then the public project, or any
	// positive project id), changed or was deleted. The gateway drops what
	// it cached for a model scope (issue #3501).
	ModelsChanged(ctx context.Context, ownerProjectID int64)
}

// Conn is the part of *nats.Conn the publisher uses.
type Conn interface {
	Publish(subject string, data []byte) error
}

// metricPublishes is the counter; the Prometheus exporter writes it as
// elitea_credential_change_publishes_total.
const metricPublishes = "elitea.credential_change.publishes"

// The outcome label of the counter. A bounded set.
//
// OutcomePublished is a publish the client accepted. The NATS server checks
// the publish permission after that and reports a denial asynchronously:
// ObserveAsyncError then counts OutcomeRefused for the same event. A refused
// publish is therefore counted twice, once as each outcome.
const (
	OutcomePublished = "published"
	OutcomeRefused   = "refused"
	OutcomeFailed    = "failed"
)

// Publisher is the NATS Notifier. It is safe for concurrent use.
type Publisher struct {
	conn     Conn
	logger   *slog.Logger
	outcomes metric.Int64Counter
}

var _ Notifier = (*Publisher)(nil)

// ErrNoConnection is a Publisher built without a connection.
var ErrNoConnection = errors.New("credential change publisher: a NATS connection is required")

// NewPublisher builds the publisher on conn. A nil logger is slog.Default; a
// nil meter is the global meter.
func NewPublisher(conn Conn, logger *slog.Logger, meter metric.Meter) (*Publisher, error) {
	if conn == nil {
		return nil, ErrNoConnection
	}
	if logger == nil {
		logger = slog.Default()
	}
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	outcomes, err := meter.Int64Counter(metricPublishes,
		metric.WithDescription("Credential change events for the LLM gateway's credential cache, by outcome."))
	if err != nil {
		logger.Warn("credential change counter not registered", "metric", metricPublishes, "error", err)
		outcomes = nil
	}
	return &Publisher{conn: conn, logger: logger, outcomes: outcomes}, nil
}

// RowChanged implements Notifier.
func (p *Publisher) RowChanged(ctx context.Context, ownerProjectID int64, configurationID string) {
	if configurationID == "" {
		// A row without an id names nothing: announce its owner's vault
		// scope instead, which drops every row of that owner.
		p.publish(ctx, natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromInt64(ownerProjectID)})
		return
	}
	p.publish(ctx, natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromInt64(ownerProjectID), ConfigurationID: configurationID})
}

// VaultChanged implements Notifier.
func (p *Publisher) VaultChanged(ctx context.Context, ownerProjectID int64) {
	p.publish(ctx, natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromInt64(ownerProjectID)})
}

// ModelsChanged implements Notifier.
func (p *Publisher) ModelsChanged(ctx context.Context, ownerProjectID int64) {
	p.publish(ctx, natsconn.CredentialChange{OwnerProjectID: objectids.ProjectIDFromInt64(ownerProjectID), Models: true})
}

func (p *Publisher) publish(ctx context.Context, change natsconn.CredentialChange) {
	if p == nil {
		return
	}
	payload, err := natsconn.EncodeCredentialChange(change)
	if err != nil {
		p.count(ctx, OutcomeRefused)
		p.logger.WarnContext(ctx, "credential change not published: the change names no valid row or project",
			"error_class", "malformed")
		return
	}
	if err := p.conn.Publish(natsconn.CredentialChangeSubject, payload); err != nil {
		p.count(ctx, OutcomeFailed)
		// The NATS error names a state (closed, reconnecting, slow
		// consumer), never a payload.
		p.logger.WarnContext(ctx, "credential change not published; the gateway cache TTL applies",
			"error_class", publishErrorClass(err))
		return
	}
	p.count(ctx, OutcomePublished)
}

// ObserveAsyncError reads one asynchronous error of the connection (the
// nats.ErrorHandler). A permission violation for a publish on
// natsconn.CredentialChangeSubject is a refused event: the account has no
// grant or no export for it, so no gateway gets it. It is counted as refused
// and logged by class. Every other error is not the publisher's, and it does
// nothing with it.
func (p *Publisher) ObserveAsyncError(err error) {
	if p == nil || !refusedPublish(err) {
		return
	}
	ctx := context.Background()
	p.count(ctx, OutcomeRefused)
	p.logger.WarnContext(ctx, "credential change refused by NATS: the account may not publish "+
		natsconn.CredentialChangeSubject+"; the gateway cache TTL applies", "error_class", "permission")
}

// refusedPublish reports a server permission violation for a publish on the
// credential change subject. The server writes
// `Permissions Violation for Publish to "SUBJECT"`.
func refusedPublish(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	return strings.Contains(text, "permissions violation for publish to") &&
		strings.Contains(text, `"`+natsconn.CredentialChangeSubject+`"`)
}

func (p *Publisher) count(ctx context.Context, outcome string) {
	if p.outcomes == nil {
		return
	}
	p.outcomes.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}

// publishErrorClass names a publish failure by a bounded class.
func publishErrorClass(err error) string {
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "closed"):
		return "closed"
	case strings.Contains(text, "reconnect"), strings.Contains(text, "buffer"):
		return "reconnecting"
	case strings.Contains(text, "permission"):
		return "permission"
	default:
		return "other"
	}
}

// Notify calls f on n when n is not nil. It is the one guard every write path
// uses, so a typed nil or a missing notifier announces nothing.
func Notify(n Notifier, f func(Notifier)) {
	if n == nil {
		return
	}
	if p, ok := n.(*Publisher); ok && p == nil {
		return
	}
	f(n)
}
