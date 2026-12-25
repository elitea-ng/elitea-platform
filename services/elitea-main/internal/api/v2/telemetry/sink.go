package telemetry

import (
	"context"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/clienttelemetry"
)

// Received is one accepted report and what the server knows of its sender.
// The kind comes from the credential, never from the body.
type Received struct {
	Report     Report
	Kind       clienttelemetry.Kind
	UserID     objectids.UserID
	ReceivedAt time.Time
}

// Sink receives every accepted report after the server's checks. It must not
// block the request for long and must not log the report's text. The
// default sink (E9.1c, issue 2698, composed in cmd/elitea-main) is Sinks of
// the collector Forwarder and the recent WindowSink; an unwired route uses
// NopSink.
//
// A report is not a security signal: no sink writes it to the signal ledger.
type Sink interface {
	Accept(ctx context.Context, received Received)
}

// NopSink accepts and forgets every report.
type NopSink struct{}

// Accept does nothing.
func (NopSink) Accept(context.Context, Received) {}
