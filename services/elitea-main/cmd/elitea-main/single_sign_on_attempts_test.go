package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	scimapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/scim"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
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
	err = composeSingleSignOnAttempts(pool, nil, authcomposition.DefaultSingleSignOnAttemptsPerMinute, addresses, nil, nil, logger)
	if err == nil {
		t.Fatal("the limiter composed without a key")
	}
	for _, want := range []string{"signin_limiter", "APPLICATION_SECRET_KEY", "ELITEA_KEYS_FILE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}

// #5012: the limit is an operator setting. Empty keeps the default, a whole
// number inside the bounds is taken, and anything else stops the boot with the
// bounds in the message, so a typing error neither lowers the limit to zero nor
// silently turns into the default.
func TestSingleSignOnAttemptsSettingIsBounded(t *testing.T) {
	read := func(value string) (int, error) {
		return singleSignOnAttemptsFromEnv(func(name string) string {
			if name != singleSignOnAttemptsEnv {
				t.Fatalf("read %s, want %s", name, singleSignOnAttemptsEnv)
			}
			return value
		})
	}
	for value, want := range map[string]int{
		"": authcomposition.DefaultSingleSignOnAttemptsPerMinute, "  ": authcomposition.DefaultSingleSignOnAttemptsPerMinute,
		"120": 120, " 600 ": 600, "30": 30, "6000": 6000,
	} {
		got, err := read(value)
		if err != nil || got != want {
			t.Errorf("%q: got %d, %v; want %d", value, got, err, want)
		}
	}
	for _, value := range []string{"0", "-5", "29", "6001", "100000", "1e3", "many", "12.5", "0x20"} {
		_, err := read(value)
		if err == nil {
			t.Errorf("%q was accepted", value)
			continue
		}
		for _, want := range []string{singleSignOnAttemptsEnv, "30", "6000", "120"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: error %q does not name %s", value, err, want)
			}
		}
	}
}

// The composition refuses a limit outside the bounds even when the caller did
// not read it from the environment.
func TestSingleSignOnAttemptsRefuseALimitOutsideTheBounds(t *testing.T) {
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
	key := []byte(strings.Repeat("k", 32))
	for _, perMinute := range []int{0, 29, 6001} {
		if err := composeSingleSignOnAttempts(pool, key, perMinute, addresses, nil, nil, logger); err == nil {
			t.Errorf("limit %d composed", perMinute)
		}
	}
}
