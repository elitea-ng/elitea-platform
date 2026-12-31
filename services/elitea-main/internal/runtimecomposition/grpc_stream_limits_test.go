package runtimecomposition

import (
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

func TestConfigGRPCStreamLimitsDefaultAndOverride(t *testing.T) {
	baseline, err := ConfigFromEnv(mapLookup(validEnvironment()))
	if err != nil {
		t.Fatal(err)
	}
	if want := (GRPCStreamLimits{Output: 32, Control: 32, Content: 16}); baseline.GRPCStreams != want {
		t.Fatalf("default stream limits = %+v, want %+v", baseline.GRPCStreams, want)
	}

	environment := validEnvironment()
	environment[EnvGRPCOutputMaxStreams] = "64"
	environment[EnvGRPCControlMaxStreams] = "8"
	environment[EnvGRPCContentMaxStreams] = "256"
	config, err := ConfigFromEnv(mapLookup(environment))
	if err != nil {
		t.Fatal(err)
	}
	if want := (GRPCStreamLimits{Output: 64, Control: 8, Content: 256}); config.GRPCStreams != want {
		t.Fatalf("stream limits = %+v, want %+v", config.GRPCStreams, want)
	}
}

func TestConfigGRPCStreamLimitsFailClosed(t *testing.T) {
	for _, name := range []string{EnvGRPCOutputMaxStreams, EnvGRPCControlMaxStreams, EnvGRPCContentMaxStreams} {
		for _, value := range []string{"0", "257", "-1", "032", "abc", "1.5", "4294967296"} {
			t.Run(name+"="+value, func(t *testing.T) {
				environment := validEnvironment()
				environment[name] = value
				_, err := ConfigFromEnv(mapLookup(environment))
				if err == nil || !strings.Contains(err.Error(), name+" must be a canonical integer from 1 to 256") {
					t.Fatalf("error = %v", err)
				}
			})
		}
	}
	// The two edges of the range are valid.
	for _, value := range []string{"1", "256"} {
		environment := validEnvironment()
		environment[EnvGRPCOutputMaxStreams] = value
		if _, err := ConfigFromEnv(mapLookup(environment)); err != nil {
			t.Fatalf("%s=%s: %v", EnvGRPCOutputMaxStreams, value, err)
		}
	}
}

func TestConfigGRPCStreamLimitsRequireExplicitEnablement(t *testing.T) {
	for _, name := range []string{EnvGRPCOutputMaxStreams, EnvGRPCControlMaxStreams, EnvGRPCContentMaxStreams} {
		_, err := ConfigFromEnv(mapLookup(map[string]string{name: "32"}))
		if err == nil || !strings.Contains(err.Error(), "require explicit enablement") {
			t.Fatalf("%s without enablement error = %v", name, err)
		}
	}
}

func TestPhaseOneGRPCPolicyTakesTheLimitAndNeverCutsARunningStream(t *testing.T) {
	policy := phaseOneGRPCPolicy(32)
	if policy.MaxConcurrentStreams != 32 || policy.MaxConnections != 64 || policy.MaxConnectionAge != 30*time.Minute {
		t.Fatalf("policy = %+v", policy)
	}
	if policy.MaxConnectionAgeGrace != runtimegrpc.ConnectionAgeGraceUnlimited {
		t.Fatalf("grace = %v, want unlimited", policy.MaxConnectionAgeGrace)
	}
	if got := contentGRPCPolicy(16).MaxConcurrentStreams; got != 16 {
		t.Fatalf("content streams = %d", got)
	}
}
