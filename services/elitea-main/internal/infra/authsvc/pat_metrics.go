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
// format (v2, legacy), issuer (user, platform, unknown) and result
// (accepted, rejected, unavailable), issue 2960. The Prometheus exporter
// writes it as elitea_auth_pat_authentications_total. It is the evidence for
// the legacy format sunset (issue 2961): accepted legacy tokens with issuer
// "user" are callers that still present a person's old token. Issuer
// "platform" (the actor PAT, project system and callback tokens) stays
// legacy until issue 2961 moves those issuers, so the legacy count cannot
// reach zero before then. "unknown" is a token that matched no row. Labels
// are bounded: no token id, no user.
const metricPATAuthentications = "elitea.auth.pat.authentications"

// The issuer label values. The validator queries answer user or platform
// (GetActivePATPrincipalByUUID, GetActivePATPrincipalByIDForSecret).
const (
	patIssuerUser     = "user"
	patIssuerPlatform = "platform"
	patIssuerUnknown  = "unknown"
)

var (
	patAuthenticationsOnce    sync.Once
	patAuthenticationsCounter metric.Int64Counter
)

func patAuthentications() metric.Int64Counter {
	patAuthenticationsOnce.Do(func() {
		counter, err := otel.Meter("elitea-main").Int64Counter(metricPATAuthentications,
			metric.WithDescription("Personal access token validations, by format (v2, legacy), issuer (user, platform, unknown) and result (accepted, rejected, unavailable)."))
		if err == nil {
			patAuthenticationsCounter = counter
		}
	})
	return patAuthenticationsCounter
}

// recordPATAuthentication records one validation. A meter that refused the
// instrument records nothing: the count is evidence, never a reason to
// refuse a request.
func recordPATAuthentication(ctx context.Context, format, issuer string, err error) {
	recordPATAuthenticationWith(ctx, patAuthentications(), format, issuer, err)
}

// recordPATAuthenticationWith records on counter (a test passes its own).
func recordPATAuthenticationWith(ctx context.Context, counter metric.Int64Counter, format, issuer string, err error) {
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
	if issuer != patIssuerUser && issuer != patIssuerPlatform {
		issuer = patIssuerUnknown
	}
	counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("format", format), attribute.String("issuer", issuer),
		attribute.String("result", result)))
}
