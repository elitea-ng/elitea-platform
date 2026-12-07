package tracing_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/tracing"
)

// The relay's collector URL: its own variable first (set by the chart while
// the services export OTLP/gRPC over mTLS), then the shared OTLP endpoint,
// then the compose default.
func TestConfigFromEnvCollectorEndpoint(t *testing.T) {
	cases := []struct {
		name, relay, shared, want string
	}{
		{"default", "", "", "http://otel-collector:4318"},
		{"shared endpoint", "", "http://collector.invalid:4318", "http://collector.invalid:4318"},
		{"relay endpoint wins", "http://collector.invalid:4318", "https://collector.invalid:4317", "http://collector.invalid:4318"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tracing.EnvCollectorEndpoint, tc.relay)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", tc.shared)
			if got := tracing.ConfigFromEnv("elitea-main").CollectorHTTPEndpoint; got != tc.want {
				t.Fatalf("CollectorHTTPEndpoint = %q, want %q", got, tc.want)
			}
		})
	}
}
