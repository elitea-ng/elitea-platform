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
// (accepted, warned, rejected, unavailable), issues 2960 and 2961. The
// Prometheus exporter writes it as elitea_auth_pat_authentications_total.
// It is the evidence for the legacy format sunset: once
// {format="legacy"} stops growing, ELITEA_PAT_LEGACY_FORMAT=reject refuses
// nothing that is in use.
//
// Issuer "platform" is a token the platform minted (its purpose, shared
// 0375) or a token of a project system identity (patIssuer); the token name
// is caller text and never read here. The platform mints only v2 tokens
// (issue 2961), so a legacy count is a person's token or one an integration
// holds. "unknown" is a token that matched no row. Result "warned" is a
// legacy token accepted under ELITEA_PAT_LEGACY_FORMAT=warn; "rejected"
// includes a legacy token refused under reject. Labels are bounded: no token
// id, no user.
const metricPATAuthentications = "elitea.auth.pat.authentications"

// The result label values.
const (
	patResultAccepted    = "accepted"
	patResultWarned      = "warned"
	patResultRejected    = "rejected"
	patResultUnavailable = "unavailable"
)

// The issuer label values (patIssuer).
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
			metric.WithDescription("Personal access token validations, by format (v2, legacy), issuer (user, platform, unknown) and result (accepted, warned, rejected, unavailable)."))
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

// recordPATAuthenticationResult records one validation with its result.
func recordPATAuthenticationResult(ctx context.Context, format, issuer, result string) {
	recordPATAuthenticationResultWith(ctx, patAuthentications(), format, issuer, result)
}

// recordPATAuthenticationWith records on counter (a test passes its own).
func recordPATAuthenticationWith(ctx context.Context, counter metric.Int64Counter, format, issuer string, err error) {
	result := patResultAccepted
	switch {
	case err == nil:
	case errors.Is(err, ErrTokenRejected):
		result = patResultRejected
	default:
		result = patResultUnavailable
	}
	recordPATAuthenticationResultWith(ctx, counter, format, issuer, result)
}

func recordPATAuthenticationResultWith(ctx context.Context, counter metric.Int64Counter, format, issuer, result string) {
	if counter == nil {
		return
	}
	if issuer != patIssuerUser && issuer != patIssuerPlatform {
		issuer = patIssuerUnknown
	}
	counter.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(
		attribute.String("format", format), attribute.String("issuer", issuer),
		attribute.String("result", result)))
}
