package observability

import (
	"context"
	"math/rand/v2"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// randomTraceID draws a trace id from a seeded source, so the share a ratio
// sampler keeps is the same on every run.
func randomTraceID(source *rand.Rand) trace.TraceID {
	var id trace.TraceID
	for i := range id {
		id[i] = byte(source.IntN(256))
	}
	return id
}

func parentContext(t *testing.T, source *rand.Rand, flags trace.TraceFlags, remote bool) context.Context {
	t.Helper()
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	parent := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: randomTraceID(source), SpanID: spanID, TraceFlags: flags, Remote: remote,
	})
	return trace.ContextWithSpanContext(context.Background(), parent)
}

func sampled(sampler sdktrace.Sampler, ctx context.Context, id trace.TraceID) bool {
	result := sampler.ShouldSample(sdktrace.SamplingParameters{ParentContext: ctx, TraceID: id, Name: "span"})
	return result.Decision == sdktrace.RecordAndSample
}

// The documented production value: 10 % of root spans, and a parent's
// decision always followed.
func TestParentBasedRatioSamplesTheShareOfRootsAndFollowsTheParent(t *testing.T) {
	t.Setenv(EnvTracesSampler, SamplerParentBasedTraceIDRatio)
	t.Setenv(EnvTracesSamplerArg, "0.1")
	cfg := ConfigFromEnv("sampler-test", "")
	sampler, err := buildSampler(cfg.TracesSampler, cfg.TracesSamplerArg)
	if err != nil {
		t.Fatalf("buildSampler: %v", err)
	}

	// Roots: no parent. With a fixed seed the count is exact on every run;
	// the tolerance states how far a fair ratio sampler may land from 10 %
	// on this many draws (about four standard deviations), so a different
	// seed would also pass.
	const roots = 20000
	source := rand.New(rand.NewPCG(2434, 1))
	kept := 0
	for range roots {
		if sampled(sampler, context.Background(), randomTraceID(source)) {
			kept++
		}
	}
	share := float64(kept) / roots
	if share < 0.09 || share > 0.11 {
		t.Fatalf("root share sampled = %.4f (%d of %d), want 0.10 +/- 0.01", share, kept, roots)
	}

	// Children: the parent decides, whatever the ratio would say of the
	// trace id, for a remote parent (a caller) and a local one alike.
	for _, remote := range []bool{true, false} {
		for range 500 {
			ctx := parentContext(t, source, trace.FlagsSampled, remote)
			if !sampled(sampler, ctx, trace.SpanContextFromContext(ctx).TraceID()) {
				t.Fatalf("a sampled parent (remote=%v) was not followed", remote)
			}
			ctx = parentContext(t, source, 0, remote)
			if sampled(sampler, ctx, trace.SpanContextFromContext(ctx).TraceID()) {
				t.Fatalf("a not-sampled parent (remote=%v) was sampled", remote)
			}
		}
	}
}

func TestSamplerDefaultStaysParentBasedAlwaysOn(t *testing.T) {
	sampler, err := buildSampler("", "")
	if err != nil {
		t.Fatalf("buildSampler: %v", err)
	}
	if !strings.HasPrefix(sampler.Description(), "ParentBased{root:AlwaysOnSampler") {
		t.Fatalf("default sampler = %s, want ParentBased(AlwaysOn)", sampler.Description())
	}
}

func TestEveryStandardSamplerNameIsAccepted(t *testing.T) {
	for _, name := range []string{
		SamplerAlwaysOn, SamplerAlwaysOff, SamplerTraceIDRatio,
		SamplerParentBasedAlwaysOn, SamplerParentBasedAlwaysOff, SamplerParentBasedTraceIDRatio,
	} {
		if _, err := buildSampler(name, "0.5"); err != nil {
			t.Errorf("buildSampler(%q): %v", name, err)
		}
	}
	// An empty argument is 1.0 for the ratio samplers (the specification).
	sampler, err := buildSampler(SamplerTraceIDRatio, "")
	if err != nil || sampler.Description() != "TraceIDRatioBased{1}" {
		t.Fatalf("traceidratio with no argument = %v, %v; want ratio 1", sampler, err)
	}
}

// A wrong value refuses the start, with the variable named, through New: the
// boot path every service takes.
func TestNewRefusesAnUnknownSamplerOrAnArgumentOutsideZeroToOne(t *testing.T) {
	for name, testCase := range map[string]struct {
		sampler, arg, variable string
	}{
		"unknown sampler":        {"parentbased_sometimes", "", EnvTracesSampler},
		"extension sampler":      {"jaeger_remote", "", EnvTracesSampler},
		"argument above one":     {SamplerParentBasedTraceIDRatio, "1.5", EnvTracesSamplerArg},
		"negative argument":      {SamplerTraceIDRatio, "-0.1", EnvTracesSamplerArg},
		"argument not a number":  {SamplerParentBasedTraceIDRatio, "ten percent", EnvTracesSamplerArg},
		"argument not a number2": {SamplerParentBasedTraceIDRatio, "NaN", EnvTracesSamplerArg},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(context.Background(), Config{
				ServiceName: "sampler-test", TracesSampler: testCase.sampler, TracesSamplerArg: testCase.arg,
			})
			if err == nil {
				t.Fatalf("New accepted %s=%q %s=%q", EnvTracesSampler, testCase.sampler, EnvTracesSamplerArg, testCase.arg)
			}
			if !strings.Contains(err.Error(), testCase.variable+"=") {
				t.Fatalf("error %q does not name %s", err, testCase.variable)
			}
		})
	}
}
