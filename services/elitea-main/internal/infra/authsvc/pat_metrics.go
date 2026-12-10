package authsvc

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// metricPATAuthentications counts personal access token validations by
// format (v2, legacy) and result (accepted, rejected, unavailable), issue
// 2960. The Prometheus exporter writes it as
// elitea_auth_pat_authentications_total. It is the evidence for the legacy
// format sunset (issue 2961): the accepted legacy count says how many callers
// still present the old format. Labels are bounded: no token id, no user.
const metricPATAuthentications = "elitea.auth.pat.authentications"

var (
	patAuthenticationsOnce    sync.Once
	patAuthenticationsCounter metric.Int64Counter
)

func patAuthentications() metric.Int64Counter {
	patAuthenticationsOnce.Do(func() {
		counter, err := otel.Meter("elitea-main").Int64Counter(metricPATAuthentications,
			metric.WithDescription("Personal access token validations, by format (v2, legacy) and result (accepted, rejected, unavailable)."))
		if err == nil {
			patAuthenticationsCounter = counter
		}
	})
	return patAuthenticationsCounter
}

// recordPATAuthentication records one validation. A meter that refused the
// instrument records nothing: the count is evidence, never a reason to
// refuse a request.
func recordPATAuthentication(ctx context.Context, format string, err error) {
	counter := patAuthentications()
	if counter == nil {
		return
	}
	result := "accepted"
	switch {
	case err == nil:
	case errors.Is(err, ErrTokenRejected):
		result = "rejected"
	default:
		result = "unavailable"
	}
	counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("format", format), attribute.String("result", result)))
}
