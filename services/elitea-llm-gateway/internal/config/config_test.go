package config

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
)

func TestFromEnvDefaults(t *testing.T) {
	// Ensure a clean environment for the keys we read.
	for _, k := range []string{
		"GATEWAY_HTTP_ADDR", "DATABASE_URL", "GATEWAY_SHUTDOWN_TIMEOUT",
		"GATEWAY_INITIAL_POOL_SIZE", "GATEWAY_PROVIDER_CONCURRENCY",
		"GATEWAY_LOG_LEVEL", "OTEL_SERVICE_NAME", "SERVICE_VERSION",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "GATEWAY_NATS_URL",
		"GATEWAY_NATS_TLS_CA_FILE", "GATEWAY_NATS_TLS_CERT_FILE", "GATEWAY_NATS_TLS_KEY_FILE",
		"LLM_BUDGET_EXPECTED_REPLICAS", "LLM_BUDGET_CB_FAILURE_THRESHOLD",
		"LLM_BUDGET_CB_OPEN_DURATION_SEC",
		"LLM_STREAM_GRACE_MS", "LLM_STREAM_DRAIN_MAX_INFLIGHT",
	} {
		t.Setenv(k, "")
	}
	// A SET but empty LLM_BUDGET_EXPECTED_REPLICAS is refused; the default
	// comes from an UNSET one. t.Setenv above restores it after the test.
	_ = os.Unsetenv("LLM_BUDGET_EXPECTED_REPLICAS")

	cfg := mustFromEnv(t)

	if cfg.HTTPAddr != ":8083" {
		t.Errorf("HTTPAddr = %q, want :8083", cfg.HTTPAddr)
	}
	if cfg.ShutdownTimeout != DefaultShutdownTimeout {
		t.Errorf("ShutdownTimeout = %v, want %v", cfg.ShutdownTimeout, DefaultShutdownTimeout)
	}
	// §9.5: the shutdown drain window MUST be at least 150s.
	if cfg.ShutdownTimeout < 150*time.Second {
		t.Errorf("ShutdownTimeout = %v, must be >= 150s (§9.5)", cfg.ShutdownTimeout)
	}
	if cfg.InitialPoolSize != DefaultInitialPoolSize {
		t.Errorf("InitialPoolSize = %d, want %d", cfg.InitialPoolSize, DefaultInitialPoolSize)
	}
	if cfg.ProviderConcurrency != DefaultProviderConcurrency {
		t.Errorf("ProviderConcurrency = %d, want %d", cfg.ProviderConcurrency, DefaultProviderConcurrency)
	}
	// §9.5: concurrency MUST be well below bifrost's 1000-worker default.
	if cfg.ProviderConcurrency >= 1000 {
		t.Errorf("ProviderConcurrency = %d, must be tuned below 1000 (§9.5)", cfg.ProviderConcurrency)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", cfg.LogLevel)
	}
	if cfg.ServiceName != "elitea-llm-gateway" {
		t.Errorf("ServiceName = %q, want elitea-llm-gateway", cfg.ServiceName)
	}
	if cfg.OTLPEndpoint != "" {
		t.Errorf("OTLPEndpoint = %q, want empty", cfg.OTLPEndpoint)
	}
	// NATS wiring defaults: URL empty (NATS disabled), scale-1 replica count,
	// and the §8.5 breaker defaults.
	if cfg.NATSURL != "" {
		t.Errorf("NATSURL = %q, want empty (NATS disabled by default)", cfg.NATSURL)
	}
	if cfg.ExpectedReplicas != DefaultNATSReplicas {
		t.Errorf("ExpectedReplicas = %d, want %d", cfg.ExpectedReplicas, DefaultNATSReplicas)
	}
	if cfg.NATSTLSCAFile != "" || cfg.NATSTLSCertFile != "" || cfg.NATSTLSKeyFile != "" {
		t.Errorf("NATS TLS material = %q/%q/%q, want empty by default", cfg.NATSTLSCAFile, cfg.NATSTLSCertFile, cfg.NATSTLSKeyFile)
	}
	if cfg.CBFailureThreshold != DefaultCBFailureThreshold {
		t.Errorf("CBFailureThreshold = %d, want %d", cfg.CBFailureThreshold, DefaultCBFailureThreshold)
	}
	if cfg.CBOpenDuration != DefaultCBOpenDuration {
		t.Errorf("CBOpenDuration = %v, want %v", cfg.CBOpenDuration, DefaultCBOpenDuration)
	}
}

// TestStreamGraceFromEnv covers the issue-#9 knobs. LLM_STREAM_GRACE_MS is the
// one env var in this package whose "0" is MEANINGFUL — it disables
// disconnect-billing rather than meaning "unset" — so it needs its own coverage:
// a refactor that routed it through the ordinary intOr helper would silently
// re-enable the mechanism (or, with the old overflow bug, silently disable it).
func TestStreamGraceFromEnv(t *testing.T) {
	cases := []struct {
		name     string
		grace    string
		limit    string
		want     time.Duration
		wantSlot int
	}{
		{"unset", "", "", DefaultStreamGrace, DefaultStreamDrainLimit},
		{"explicit zero disables", "0", "", 0, DefaultStreamDrainLimit},
		{"valid override", "1200", "64", 1200 * time.Millisecond, 64},
		{"clamped to max", "60000", "", MaxStreamGrace, DefaultStreamDrainLimit},
		{"exactly max", "15000", "", MaxStreamGrace, DefaultStreamDrainLimit},
		// Overflow: n*time.Millisecond wraps NEGATIVE, which must not slip past
		// the clamp and disable the mechanism. 9223372036854 ms is still under
		// MaxInt64 nanoseconds and does NOT overflow, so it proved nothing
		// about the clamp; these two do (MaxInt64/1e6 ≈ 9223372036854.77).
		{"overflow clamps to max", "9223372036855", "", MaxStreamGrace, DefaultStreamDrainLimit},
		{"max int overflow clamps to max", "9223372036854775807", "", MaxStreamGrace, DefaultStreamDrainLimit},
		{"negative falls back", "-1", "", DefaultStreamGrace, DefaultStreamDrainLimit},
		{"garbage falls back", "abc", "", DefaultStreamGrace, DefaultStreamDrainLimit},
		{"duration string falls back", "5s", "", DefaultStreamGrace, DefaultStreamDrainLimit},
		{"invalid limit falls back", "", "0", DefaultStreamGrace, DefaultStreamDrainLimit},
		{"negative limit falls back", "", "-4", DefaultStreamGrace, DefaultStreamDrainLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LLM_STREAM_GRACE_MS", tc.grace)
			t.Setenv("LLM_STREAM_DRAIN_MAX_INFLIGHT", tc.limit)
			cfg := mustFromEnv(t)
			if cfg.StreamGrace != tc.want {
				t.Errorf("StreamGrace = %v, want %v", cfg.StreamGrace, tc.want)
			}
			if cfg.StreamDrainLimit != tc.wantSlot {
				t.Errorf("StreamDrainLimit = %d, want %d", cfg.StreamDrainLimit, tc.wantSlot)
			}
		})
	}
}

func TestFromEnvOverrides(t *testing.T) {
	t.Setenv("GATEWAY_HTTP_ADDR", ":9999")
	t.Setenv("DATABASE_URL", "postgres://db/x")
	t.Setenv("GATEWAY_SHUTDOWN_TIMEOUT", "200s")
	t.Setenv("GATEWAY_INITIAL_POOL_SIZE", "42")
	t.Setenv("GATEWAY_PROVIDER_CONCURRENCY", "7")
	t.Setenv("GATEWAY_LOG_LEVEL", "debug")
	t.Setenv("OTEL_SERVICE_NAME", "gw-test")
	t.Setenv("SERVICE_VERSION", "1.2.3")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4317")
	t.Setenv("GATEWAY_NATS_URL", "nats://nats:4222")
	t.Setenv("GATEWAY_NATS_TLS_CA_FILE", "/etc/nats-client/ca.crt")
	t.Setenv("GATEWAY_NATS_TLS_CERT_FILE", "/etc/nats-client/tls.crt")
	t.Setenv("GATEWAY_NATS_TLS_KEY_FILE", "/etc/nats-client/tls.key")
	t.Setenv("LLM_BUDGET_EXPECTED_REPLICAS", "3")
	t.Setenv("LLM_BUDGET_CB_FAILURE_THRESHOLD", "5")
	t.Setenv("LLM_BUDGET_CB_OPEN_DURATION_SEC", "20")

	cfg := mustFromEnv(t)

	if cfg.HTTPAddr != ":9999" {
		t.Errorf("HTTPAddr = %q", cfg.HTTPAddr)
	}
	if cfg.DatabaseURL != "postgres://db/x" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if cfg.ShutdownTimeout != 200*time.Second {
		t.Errorf("ShutdownTimeout = %v", cfg.ShutdownTimeout)
	}
	if cfg.InitialPoolSize != 42 {
		t.Errorf("InitialPoolSize = %d", cfg.InitialPoolSize)
	}
	if cfg.ProviderConcurrency != 7 {
		t.Errorf("ProviderConcurrency = %d", cfg.ProviderConcurrency)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("LogLevel = %q", cfg.LogLevel)
	}
	if cfg.ServiceName != "gw-test" {
		t.Errorf("ServiceName = %q", cfg.ServiceName)
	}
	if cfg.ServiceVersion != "1.2.3" {
		t.Errorf("ServiceVersion = %q", cfg.ServiceVersion)
	}
	if cfg.OTLPEndpoint != "http://collector:4317" {
		t.Errorf("OTLPEndpoint = %q", cfg.OTLPEndpoint)
	}
	if cfg.NATSURL != "nats://nats:4222" {
		t.Errorf("NATSURL = %q", cfg.NATSURL)
	}
	if cfg.ExpectedReplicas != 3 {
		t.Errorf("ExpectedReplicas = %d, want 3", cfg.ExpectedReplicas)
	}
	if cfg.NATSTLSCAFile != "/etc/nats-client/ca.crt" || cfg.NATSTLSCertFile != "/etc/nats-client/tls.crt" || cfg.NATSTLSKeyFile != "/etc/nats-client/tls.key" {
		t.Errorf("NATS TLS material = %q/%q/%q", cfg.NATSTLSCAFile, cfg.NATSTLSCertFile, cfg.NATSTLSKeyFile)
	}
	if cfg.CBFailureThreshold != 5 {
		t.Errorf("CBFailureThreshold = %d, want 5", cfg.CBFailureThreshold)
	}
	if cfg.CBOpenDuration != 20*time.Second {
		t.Errorf("CBOpenDuration = %v, want 20s", cfg.CBOpenDuration)
	}
}

func TestFromEnvInvalidValuesFallBackToDefaults(t *testing.T) {
	t.Setenv("GATEWAY_SHUTDOWN_TIMEOUT", "not-a-duration")
	t.Setenv("GATEWAY_INITIAL_POOL_SIZE", "-5")
	t.Setenv("GATEWAY_PROVIDER_CONCURRENCY", "abc")
	t.Setenv("LLM_BUDGET_CB_FAILURE_THRESHOLD", "-1")
	t.Setenv("LLM_BUDGET_CB_OPEN_DURATION_SEC", "notint")

	cfg := mustFromEnv(t)

	if cfg.ShutdownTimeout != DefaultShutdownTimeout {
		t.Errorf("ShutdownTimeout = %v, want default on invalid input", cfg.ShutdownTimeout)
	}
	if cfg.InitialPoolSize != DefaultInitialPoolSize {
		t.Errorf("InitialPoolSize = %d, want default on non-positive input", cfg.InitialPoolSize)
	}
	if cfg.ProviderConcurrency != DefaultProviderConcurrency {
		t.Errorf("ProviderConcurrency = %d, want default on invalid input", cfg.ProviderConcurrency)
	}
	// Non-positive / non-numeric NATS knobs fall back to the §8.5 defaults.
	// LLM_BUDGET_EXPECTED_REPLICAS is the exception: see
	// TestExpectedReplicasFromEnv.
	if cfg.CBFailureThreshold != DefaultCBFailureThreshold {
		t.Errorf("CBFailureThreshold = %d, want default on invalid input", cfg.CBFailureThreshold)
	}
	if cfg.CBOpenDuration != DefaultCBOpenDuration {
		t.Errorf("CBOpenDuration = %v, want default on invalid input", cfg.CBOpenDuration)
	}
}

// TestSelfLLMOriginsParsing covers the GATEWAY_SELF_LLM_ORIGINS CSV parse
// (BFF.6): trim, drop empties, nil when unset.
func TestSelfLLMOriginsParsing(t *testing.T) {
	t.Setenv("GATEWAY_SELF_LLM_ORIGINS", " https://dev.elitea.ai/llm/v1 ,, http://elitea-main:8080/llm/v1 ")
	cfg := mustFromEnv(t)
	if len(cfg.SelfLLMOrigins) != 2 ||
		cfg.SelfLLMOrigins[0] != "https://dev.elitea.ai/llm/v1" ||
		cfg.SelfLLMOrigins[1] != "http://elitea-main:8080/llm/v1" {
		t.Fatalf("SelfLLMOrigins = %#v, want two trimmed origins", cfg.SelfLLMOrigins)
	}

	t.Setenv("GATEWAY_SELF_LLM_ORIGINS", "")
	if got := mustFromEnv(t).SelfLLMOrigins; got != nil {
		t.Fatalf("SelfLLMOrigins = %#v with unset env, want nil", got)
	}
}

// TestPublicProjectID covers the shared-project scope switch (issue #316).
// Unset must stay unset: the gateway then reads the caller's project only, and
// no deployment changes behaviour when it upgrades.
func TestPublicProjectID(t *testing.T) {
	const guid = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	cases := []struct {
		name string
		env  string
		want string
		bad  bool
	}{
		{name: "unset disables the shared scope", env: "", want: ""},
		{name: "a GUID arms it", env: guid, want: guid},
		{name: "the nil GUID is refused", env: "00000000-0000-0000-0000-000000000000", bad: true},
		{name: "an old number is kept for the translation", env: "42", want: ""},
		{name: "upper case is refused", env: "0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D", bad: true},
		{name: "no dashes is refused", env: "0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d", bad: true},
		{name: "an injection attempt is refused", env: "1; DROP TABLE", bad: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ELITEA_AI_PROJECT_ID", tc.env)
			cfg, err := FromEnv()
			if tc.bad {
				if err == nil {
					t.Fatalf("FromEnv accepted %q", tc.env)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.PublicProjectIDString(); got != tc.want {
				t.Errorf("PublicProjectIDString() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestWorkloadIdentityEnabledIsStrict: GATEWAY_WORKLOAD_IDENTITY_ENABLED lends
// the pod's Google identity to platform credentials, so only the exact word
// "true" arms it. Every loose spelling stays off.
func TestWorkloadIdentityEnabledIsStrict(t *testing.T) {
	for raw, want := range map[string]bool{
		"": false, "true": true, "false": false,
		"TRUE": false, "True": false, "1": false, "yes": false, "t": false, " true": false,
	} {
		t.Setenv("GATEWAY_WORKLOAD_IDENTITY_ENABLED", raw)
		if got := mustFromEnv(t).WorkloadIdentityEnabled; got != want {
			t.Errorf("GATEWAY_WORKLOAD_IDENTITY_ENABLED=%q: got %v, want %v", raw, got, want)
		}
	}
}

// askerStub answers GetPublicProject like elitea-main does for the stored
// entries of the upgrade (see upgradesettings.PublicProjectFor, which holds the
// same cases in TestThePublicProjectSettingGivesOneResultInBothServices).
type askerStub struct {
	first, sev string
	err        error
	asked      *[]string
}

func (a askerStub) GetPublicProject(_ context.Context, in *gatewayv1.GetPublicProjectRequest, _ ...grpc.CallOption) (*gatewayv1.GetPublicProjectResponse, error) {
	if a.asked != nil {
		*a.asked = append(*a.asked, in.GetValue())
	}
	if a.err != nil {
		return nil, a.err
	}
	switch in.GetValue() {
	case "", "1":
		return &gatewayv1.GetPublicProjectResponse{ProjectId: a.first}, nil
	case "7":
		return &gatewayv1.GetPublicProjectResponse{ProjectId: a.sev, Note: "translated"}, nil
	}
	return nil, status.Error(codes.FailedPrecondition, "no translation")
}

// TestResolvePublicProject holds the same cases as the table test of
// internal/upgradesettings: one value, one answer, in elitea-main and in the
// gateway. The gateway holds no rule of its own: a GUID wins and needs no call,
// everything else is what elitea-main answers.
func TestResolvePublicProject(t *testing.T) {
	const (
		first = "0b7c6f9e-2a4d-4d38-9a51-6f1d3c2b7e10" // old number 1
		sev   = "9a0c1d2e-3f40-4a51-8b62-7c8d9e0f1a2b" // old number 7
		named = "3d5e7f90-1a2b-4c3d-8e4f-5a6b7c8d9e01" // a GUID that a person set
	)
	cases := []struct {
		name      string
		env       string
		want      string
		bad       bool
		wantAsked []string
	}{
		{name: "empty uses the stored default", env: "", want: first, wantAsked: []string{""}},
		{name: "the number of the entry", env: "1", want: first, wantAsked: []string{"1"}},
		{name: "another number in the stored numbers", env: "7", want: sev, wantAsked: []string{"7"}},
		{name: "a number nothing translates is refused", env: "99", bad: true, wantAsked: []string{"99"}},
		{name: "a GUID wins over the stored entry", env: named, want: named},
		{name: "text is refused", env: "public", bad: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ELITEA_AI_PROJECT_ID", tc.env)
			cfg, err := FromEnv()
			var asked []string
			var res PublicProjectResolution
			if err == nil {
				res, err = ResolvePublicProject(context.Background(), cfg, askerStub{first: first, sev: sev, asked: &asked})
			}
			if tc.bad {
				if err == nil {
					t.Fatalf("accepted %q", tc.env)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if res.ID.Valid() {
				got = res.ID.String()
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if strings.Join(asked, ",") != strings.Join(tc.wantAsked, ",") {
				t.Errorf("asked %v, want %v", asked, tc.wantAsked)
			}
		})
	}
	if _, err := ResolvePublicProject(context.Background(), Config{}, askerStub{err: errors.New("down")}); err == nil {
		t.Error("an unreachable elitea-main must be an error")
	}
	if _, err := ResolvePublicProject(context.Background(), Config{}, nil); err == nil {
		t.Error("no way to ask must be an error")
	}
}
