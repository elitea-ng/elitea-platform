package main

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	scimapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/scim"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

// singleSignOnAttemptsEnv sets the per-client limit of sign-in starts and
// answers per minute for OpenID Connect and SAML (#5012). Empty keeps the
// default, 120. A value outside authcomposition's bounds, or one that is not
// a whole number, stops the boot and names the bounds: a limit that is
// silently replaced by the default hides the typo, and a limit read as zero
// would refuse everyone.
const singleSignOnAttemptsEnv = "ELITEA_SSO_ATTEMPTS_PER_MINUTE"

// singleSignOnAttemptsFromEnv reads singleSignOnAttemptsEnv.
func singleSignOnAttemptsFromEnv(getenv func(string) string) (int, error) {
	raw := strings.TrimSpace(getenv(singleSignOnAttemptsEnv))
	if raw == "" {
		return authcomposition.DefaultSingleSignOnAttemptsPerMinute, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || !authcomposition.ValidSingleSignOnAttemptsPerMinute(value) {
		return 0, fmt.Errorf("%s must be a whole number from %d to %d (default %d), got %q",
			singleSignOnAttemptsEnv, authcomposition.MinSingleSignOnAttemptsPerMinute,
			authcomposition.MaxSingleSignOnAttemptsPerMinute,
			authcomposition.DefaultSingleSignOnAttemptsPerMinute, raw)
	}
	return value, nil
}

// composeSingleSignOnAttempts puts the OIDC begin/callback and SAML begin/ACS
// behind the shared PostgreSQL attempt limiter (#1078; see
// internal/api/v2/auth/signin_attempts.go).
//
// The limiter keys per client, so it needs the real client address. Without
// trusted proxy CIDRs (ELITEA_TRUSTED_PROXY_CIDRS or the Form document's
// trusted_proxy_cidrs) every request behind an ingress looks like the
// ingress, and one window would hold every user: the planes then run
// unlimited and the boot says so. A limiter that cannot be built stops the
// boot, and so does a limiter without its key (the signin_limiter purpose,
// unconfigured when neither APPLICATION_SECRET_KEY nor a signin_limiter entry
// in ELITEA_KEYS_FILE is set): the planes never run unlimited for want of a
// key, and the error names what to set.
func composeSingleSignOnAttempts(
	pool *pgxpool.Pool,
	attemptKey []byte,
	perMinute int,
	addresses *scimapi.ClientAddressResolver,
	oidc *v2auth.OIDCHandler,
	saml *v2auth.SAMLHandler,
	logger *slog.Logger,
) error {
	if pool == nil {
		logger.Warn("single sign-on runs without a sign-in attempt limiter: no PostgreSQL pool")
		return nil
	}
	if !addresses.Configured() {
		logger.Warn("single sign-on runs without a sign-in attempt limiter: no trusted proxy CIDRs, "+
			"so a client cannot be told from the ingress",
			"env", trustedProxyCIDRsEnv)
		return nil
	}
	if len(attemptKey) == 0 {
		return fmt.Errorf("compose the single sign-on attempt limiter: the %s purpose has no key; "+
			"set %s or add a %s entry to %s", keys.SignInLimiter, keys.ApplicationSecretEnv, keys.SignInLimiter, keys.FileEnv)
	}
	admitter, err := authcomposition.NewSingleSignOnAttemptAdmitter(pool, attemptKey, perMinute)
	if err != nil {
		return fmt.Errorf("compose the single sign-on attempt limiter: %w", err)
	}
	oidc.WithAttemptLimiter(admitter, addresses)
	saml.WithAttemptLimiter(admitter, addresses)
	logger.Info("single sign-on attempt limiter composed", "per_client_per_minute", perMinute,
		"env", singleSignOnAttemptsEnv)
	return nil
}
