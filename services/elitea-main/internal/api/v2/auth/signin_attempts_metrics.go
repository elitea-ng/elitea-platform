package auth

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// metricSignInRefusals counts the single-sign-on attempts the per-client
// limiter refused (#5012), by plane (oidc, saml) and stage (the limiter's
// stage names: oidc_begin, oidc_callback, saml_begin, saml_acs). The
// Prometheus exporter writes it as elitea_auth_signin_throttled_total. A
// count that keeps growing while the sign-ins are legitimate is the evidence
// that a company behind one address needs ELITEA_SSO_ATTEMPTS_PER_MINUTE
// raised; the security signal (access.authn_throttled) stays the record of
// who was refused. Labels are bounded: no address, no client key, no user.
const metricSignInRefusals = "elitea.auth.signin.throttled"

var (
	signInRefusalsOnce    sync.Once
	signInRefusalsCounter metric.Int64Counter
)

func signInRefusals() metric.Int64Counter {
	signInRefusalsOnce.Do(func() {
		counter, err := otel.Meter("elitea-main").Int64Counter(metricSignInRefusals,
			metric.WithDescription("Single sign-on attempts refused by the per-client limiter, by plane (oidc, saml) and stage."))
		if err == nil {
			signInRefusalsCounter = counter
		}
	})
	return signInRefusalsCounter
}

// signInRefusalCounter is the instrument the limiter's refusals count on; a
// test replaces it with one on a reader it holds.
var signInRefusalCounter = signInRefusals

func recordSignInRefusal(ctx context.Context, plane browserapp.SignInPlane, stage browserapp.BrowserAttemptStage) {
	recordSignInRefusalWith(ctx, signInRefusalCounter(), plane, stage)
}

// recordSignInRefusalWith records one refusal. A meter that refused the
// instrument records nothing: the count is evidence, never a reason to
// refuse a request.
func recordSignInRefusalWith(ctx context.Context, counter metric.Int64Counter, plane browserapp.SignInPlane, stage browserapp.BrowserAttemptStage) {
	if counter == nil {
		return
	}
	counter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("plane", string(plane)), attribute.String("stage", string(stage))))
}
