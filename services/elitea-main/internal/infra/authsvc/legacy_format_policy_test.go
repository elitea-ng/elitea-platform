package authsvc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

func TestParseLegacyFormatPolicy(t *testing.T) {
	for value, want := range map[string]LegacyFormatPolicy{
		"":         LegacyFormatReject,
		"accept":   LegacyFormatAccept,
		" WARN ":   LegacyFormatWarn,
		"Reject":   LegacyFormatReject,
		"warn\n":   LegacyFormatWarn,
		"\taccept": LegacyFormatAccept,
	} {
		got, err := ParseLegacyFormatPolicy(value)
		if err != nil || got != want {
			t.Errorf("ParseLegacyFormatPolicy(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	// A typo must stop the boot, not leave the old format on.
	for _, value := range []string{"rejected", "off", "true", "deny", "accept,warn"} {
		if _, err := ParseLegacyFormatPolicy(value); err == nil {
			t.Errorf("ParseLegacyFormatPolicy(%q) accepted an unknown value", value)
		}
	}
}

func TestLegacyFormatPolicyFromEnv(t *testing.T) {
	t.Setenv(LegacyFormatEnv, "reject")
	if got, err := LegacyFormatPolicyFromEnv(); err != nil || got != LegacyFormatReject {
		t.Fatalf("LegacyFormatPolicyFromEnv = %q, %v", got, err)
	}
	t.Setenv(LegacyFormatEnv, "bogus")
	if _, err := LegacyFormatPolicyFromEnv(); err == nil {
		t.Fatal("an invalid value was accepted")
	}
}

const legacyPolicyTestKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func legacyPolicyValidator(t *testing.T, policy LegacyFormatPolicy) (*LocalValidator, string) {
	t.Helper()
	uuid := "8ce4be49-0d10-4f05-a63f-d6d46f99a3f0"
	token, err := SignBaselinePAT([]byte(legacyPolicyTestKey), &uuid, nil)
	if err != nil {
		t.Fatal(err)
	}
	validator := (&LocalValidator{
		secretKey: []byte(legacyPolicyTestKey),
		queries: activePATQueriesFunc(func(context.Context, string) (sqlcgen.GetActivePATPrincipalByUUIDRow, error) {
			return sqlcgen.GetActivePATPrincipalByUUIDRow{TokenID: objectids.TokenIDFromTestNumber(42), UserID: objectids.UserIDFromTestNumber(7), Email: "owner@example.test"}, nil
		}),
	}).WithLegacyFormatPolicy(policy)
	return validator, token
}

// collectPATResults installs a manual metric reader for the counter and
// answers the points of the legacy format.
func collectPATResults(t *testing.T) func() map[string]int64 {
	t.Helper()
	previous := otel.GetMeterProvider()
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	resetPATMetricsForTest()
	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		resetPATMetricsForTest()
	})
	return func() map[string]int64 {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				sum, ok := m.Data.(metricdata.Sum[int64])
				if !ok || m.Name != metricPATAuthentications {
					continue
				}
				for _, point := range sum.DataPoints {
					format, _ := point.Attributes.Value(attribute.Key("format"))
					result, _ := point.Attributes.Value(attribute.Key("result"))
					if format.AsString() == PATFormatLegacy {
						got[result.AsString()] += point.Value
					}
				}
			}
		}
		return got
	}
}

func TestLegacyFormatRejectIsTheDefault(t *testing.T) {
	results := collectPATResults(t)
	validator, token := legacyPolicyValidator(t, "")
	_, err := validator.ValidateToken(context.Background(), token)
	if !errors.Is(err, auth.ErrLegacyPATFormat) {
		t.Fatalf("the default error = %v, want ErrLegacyPATFormat", err)
	}
	if got := results(); got[patResultRejected] != 1 || len(got) != 1 {
		t.Fatalf("legacy results = %v, want one rejected", got)
	}
}

// accept stays as the explicit opt-out.
func TestLegacyFormatAcceptIsAnExplicitOptOut(t *testing.T) {
	results := collectPATResults(t)
	validator, token := legacyPolicyValidator(t, LegacyFormatAccept)
	user, err := validator.ValidateToken(context.Background(), token)
	if err != nil {
		t.Fatalf("accept refused a legacy token: %v", err)
	}
	if user.LegacyFormatWarned || user.CredentialFormat != PATFormatLegacy {
		t.Fatalf("accept marked the principal: %+v", user)
	}
	if got := results(); got[patResultAccepted] != 1 || len(got) != 1 {
		t.Fatalf("legacy results = %v, want one accepted", got)
	}
}

// warn accepts the token, marks the principal for the audit row and counts
// the result as warned.
func TestLegacyFormatWarnAcceptsAndRecordsTheAnnotation(t *testing.T) {
	results := collectPATResults(t)
	validator, token := legacyPolicyValidator(t, LegacyFormatWarn)
	user, err := validator.ValidateToken(context.Background(), token)
	if err != nil {
		t.Fatalf("warn refused a legacy token: %v", err)
	}
	if !user.LegacyFormatWarned || user.UserID != objectids.UserIDFromTestNumber(7).String() {
		t.Fatalf("warn did not mark the principal: %+v", user)
	}
	if got := results(); got[patResultWarned] != 1 || len(got) != 1 {
		t.Fatalf("legacy results = %v, want one warned", got)
	}
}

// reject refuses an otherwise valid legacy token with the reason of its own.
func TestLegacyFormatRejectRefusesWithItsReason(t *testing.T) {
	results := collectPATResults(t)
	validator, token := legacyPolicyValidator(t, LegacyFormatReject)
	user, err := validator.ValidateToken(context.Background(), token)
	if !errors.Is(err, auth.ErrLegacyPATFormat) || !errors.Is(err, auth.ErrCredentialRejected) {
		t.Fatalf("reject error = %v, want ErrLegacyPATFormat", err)
	}
	if user.UserID != "" || user.TokenID != "" {
		t.Fatalf("reject returned a principal: %+v", user)
	}
	if got := results(); got[patResultRejected] != 1 || len(got) != 1 {
		t.Fatalf("legacy results = %v, want one rejected", got)
	}
}

// The switch applies only to legacy tokens: a v2 token is accepted under
// reject, and a bad legacy token keeps its ordinary answer.
func TestLegacyFormatRejectLeavesV2AndBadTokensAlone(t *testing.T) {
	store := &patV2Store{rows: map[int64]sqlcgen.GetActivePATPrincipalByIDForSecretRow{}}
	bearer := issueV2(t, store, 42)
	validator := (&LocalValidator{secretKey: []byte(legacyPolicyTestKey), v2queries: store}).
		WithLegacyFormatPolicy(LegacyFormatReject)
	if _, err := validator.ValidateToken(context.Background(), bearer); err != nil {
		t.Fatalf("reject refused a v2 token: %v", err)
	}

	legacy, token := legacyPolicyValidator(t, LegacyFormatReject)
	legacy.queries = activePATQueriesFunc(func(context.Context, string) (sqlcgen.GetActivePATPrincipalByUUIDRow, error) {
		return sqlcgen.GetActivePATPrincipalByUUIDRow{}, errNoRowsForPolicyTest
	})
	_, err := legacy.ValidateToken(context.Background(), token)
	if errors.Is(err, auth.ErrLegacyPATFormat) || !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("an unknown legacy token error = %v, want the ordinary rejection", err)
	}
	expired := time.Now().Add(-time.Hour)
	uuid := "8ce4be49-0d10-4f05-a63f-d6d46f99a3f0"
	old, err := SignBaselinePAT([]byte(legacyPolicyTestKey), &uuid, &expired)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ValidateToken(context.Background(), old); errors.Is(err, auth.ErrLegacyPATFormat) {
		t.Fatal("an expired legacy token got the sunset reason")
	}
}

var errNoRowsForPolicyTest = pgx.ErrNoRows

// resetPATMetricsForTest makes the next validation build the counter on the
// current global meter provider. The tests that call it are not parallel.
func resetPATMetricsForTest() {
	patAuthenticationsOnce = sync.Once{}
	patAuthenticationsCounter = nil
}
