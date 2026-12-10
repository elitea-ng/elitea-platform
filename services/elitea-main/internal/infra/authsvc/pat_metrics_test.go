package authsvc

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// The counter carries the issuer (issue 2960): a platform-issued legacy
// token stays legacy until issue 2961, so the sunset evidence is the legacy
// count with issuer "user". A value the queries never answer is "unknown",
// so the label stays bounded.
func TestThePATCounterLabelsTheIssuer(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	counter, err := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test").
		Int64Counter(metricPATAuthentications)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	recordPATAuthenticationWith(ctx, counter, PATFormatLegacy, patIssuerPlatform, nil)
	recordPATAuthenticationWith(ctx, counter, PATFormatLegacy, patIssuerUser, nil)
	recordPATAuthenticationWith(ctx, counter, PATFormatV2, patIssuerUser, nil)
	recordPATAuthenticationWith(ctx, counter, PATFormatV2, patIssuerUnknown, ErrTokenRejected)
	recordPATAuthenticationWith(ctx, counter, PATFormatLegacy, "someone-else", errors.New("db down"))

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	got := map[[3]string]int64{}
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != metricPATAuthentications {
				continue
			}
			for _, point := range sum.DataPoints {
				value := func(key string) string {
					v, _ := point.Attributes.Value(attribute.Key(key))
					return v.AsString()
				}
				got[[3]string{value("format"), value("issuer"), value("result")}] += point.Value
			}
		}
	}
	want := map[[3]string]int64{
		{"legacy", "platform", "accepted"}:   1,
		{"legacy", "user", "accepted"}:       1,
		{"v2", "user", "accepted"}:           1,
		{"v2", "unknown", "rejected"}:        1,
		{"legacy", "unknown", "unavailable"}: 1,
	}
	if len(got) != len(want) {
		t.Fatalf("points = %v, want %v", got, want)
	}
	for key, count := range want {
		if got[key] != count {
			t.Fatalf("points = %v, want %v", got, want)
		}
	}
}

// The issuer comes from the owner's address, which no caller chooses, and
// never from the token name, which any caller chooses.
func TestThePATIssuerIsTheOwnersNotTheName(t *testing.T) {
	for email, want := range map[string]string{
		"system_user_7@centry.user":      patIssuerPlatform,
		"owner@example.test":             patIssuerUser,
		"system_user_7@centry.user.evil": patIssuerUser,
		"":                               patIssuerUser,
	} {
		if got := patIssuer(email); got != want {
			t.Errorf("patIssuer(%q) = %q, want %q", email, got, want)
		}
	}
}
