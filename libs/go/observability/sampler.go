package observability

import (
	"fmt"
	"strconv"
	"strings"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// The two standard sampler variables (OpenTelemetry SDK environment
// specification). The SDK reads them too, but it falls back to its default
// on a value it does not know and says so only through the global error
// handler, so a typo would run a production install at the wrong rate with
// nothing in the log. New reads them here and refuses to start instead.
const (
	EnvTracesSampler    = "OTEL_TRACES_SAMPLER"
	EnvTracesSamplerArg = "OTEL_TRACES_SAMPLER_ARG"
)

// The sampler names this package accepts: the standard values that need no
// extension (jaeger_remote and xray need one and are refused).
const (
	SamplerAlwaysOn                = "always_on"
	SamplerAlwaysOff               = "always_off"
	SamplerTraceIDRatio            = "traceidratio"
	SamplerParentBasedAlwaysOn     = "parentbased_always_on"
	SamplerParentBasedAlwaysOff    = "parentbased_always_off"
	SamplerParentBasedTraceIDRatio = "parentbased_traceidratio"
)

// buildSampler turns the two variables into a sampler. An empty name keeps
// the SDK default, parentbased_always_on, which is what every service ran
// before the variables were read. The argument is read for the two ratio
// samplers only (the specification ignores it for the others); empty means
// 1.0 there, as the specification says.
//
// Every parent-based sampler follows the caller's decision for a remote or
// local parent: a sampled parent is always recorded and a not-sampled one
// never is. The ratio applies to root spans only. That is what makes the
// documented production value (parentbased_traceidratio, 0.1) keep whole
// traces: a trace that was sampled where it started stays sampled at every
// hop.
func buildSampler(name, arg string) (sdktrace.Sampler, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "", SamplerParentBasedAlwaysOn:
		return sdktrace.ParentBased(sdktrace.AlwaysSample()), nil
	case SamplerAlwaysOn:
		return sdktrace.AlwaysSample(), nil
	case SamplerAlwaysOff:
		return sdktrace.NeverSample(), nil
	case SamplerParentBasedAlwaysOff:
		return sdktrace.ParentBased(sdktrace.NeverSample()), nil
	case SamplerTraceIDRatio, SamplerParentBasedTraceIDRatio:
		ratio, err := samplerRatio(arg)
		if err != nil {
			return nil, err
		}
		if name == SamplerTraceIDRatio {
			return sdktrace.TraceIDRatioBased(ratio), nil
		}
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio)), nil
	default:
		return nil, fmt.Errorf("observability: %s=%q is not a supported sampler (use one of %s, %s, %s, %s, %s, %s)",
			EnvTracesSampler, name,
			SamplerAlwaysOn, SamplerAlwaysOff, SamplerTraceIDRatio,
			SamplerParentBasedAlwaysOn, SamplerParentBasedAlwaysOff, SamplerParentBasedTraceIDRatio)
	}
}

func samplerRatio(arg string) (float64, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return 1, nil
	}
	ratio, err := strconv.ParseFloat(arg, 64)
	// NaN fails both comparisons, so it is refused here too.
	if err != nil || !(ratio >= 0 && ratio <= 1) {
		return 0, fmt.Errorf("observability: %s=%q must be a number from 0 to 1", EnvTracesSamplerArg, arg)
	}
	return ratio, nil
}
