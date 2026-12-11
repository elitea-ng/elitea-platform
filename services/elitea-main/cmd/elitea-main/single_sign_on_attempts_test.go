package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	scimapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/scim"
)

// Issue 2972: a single sign-on deployment whose signin_limiter purpose has no
// key (an sso_session key in the keys file but no APPLICATION_SECRET_KEY)
// stops the boot with an error that names what to set, rather than running
// the sign-in planes without their attempt limiter.
func TestSingleSignOnAttemptsRefuseAMissingLimiterKey(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	addresses, err := scimapi.NewClientAddressResolver([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err = composeSingleSignOnAttempts(pool, nil, addresses, nil, nil, logger)
	if err == nil {
		t.Fatal("the limiter composed without a key")
	}
	for _, want := range []string{"signin_limiter", "APPLICATION_SECRET_KEY", "ELITEA_KEYS_FILE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}
