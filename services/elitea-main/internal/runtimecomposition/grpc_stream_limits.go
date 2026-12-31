package runtimecomposition

import (
	"fmt"
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

// Environment names of the concurrent-stream limits of the three private
// runtime listeners. They are rendered by the chart from runtime.grpc.*.
const (
	EnvGRPCOutputMaxStreams  = "ELITEA_RUNTIME_GRPC_OUTPUT_MAX_STREAMS"
	EnvGRPCControlMaxStreams = "ELITEA_RUNTIME_GRPC_CONTROL_MAX_STREAMS"
	EnvGRPCContentMaxStreams = "ELITEA_RUNTIME_GRPC_CONTENT_MAX_STREAMS"
)

const (
	defaultGRPCOutputMaxStreams  = 32
	defaultGRPCControlMaxStreams = 32
	defaultGRPCContentMaxStreams = 16
)

// GRPCStreamLimits are the concurrent HTTP/2 streams each private listener
// serves per connection. A zero field means the built-in default. One worker
// holds one connection per listener and streams one run per Output stream, so
// the Output limit must cover the worker's delivery concurrency plus the one
// stream it keeps for security signals.
type GRPCStreamLimits struct {
	Output  uint32
	Control uint32
	Content uint32
}

// withDefaults fills every zero field with the built-in default.
func (l GRPCStreamLimits) withDefaults() GRPCStreamLimits {
	if l.Output == 0 {
		l.Output = defaultGRPCOutputMaxStreams
	}
	if l.Control == 0 {
		l.Control = defaultGRPCControlMaxStreams
	}
	if l.Content == 0 {
		l.Content = defaultGRPCContentMaxStreams
	}
	return l
}

// GRPCStreamLimitsFromEnv reads the three limits. An unset or empty variable
// keeps the default; a value that is not a canonical integer from 1 to the
// transport's maximum is an error that names the variable.
func GRPCStreamLimitsFromEnv(lookup LookupEnv) (GRPCStreamLimits, error) {
	var limits GRPCStreamLimits
	for _, entry := range []struct {
		name string
		into *uint32
	}{
		{EnvGRPCOutputMaxStreams, &limits.Output},
		{EnvGRPCControlMaxStreams, &limits.Control},
		{EnvGRPCContentMaxStreams, &limits.Content},
	} {
		raw, _ := lookup(entry.name)
		if raw == "" {
			continue
		}
		parsed, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || parsed < 1 || parsed > runtimegrpc.MaxPrivateConcurrentStreams || strconv.FormatUint(parsed, 10) != raw {
			return GRPCStreamLimits{}, fmt.Errorf("%s must be a canonical integer from 1 to %d", entry.name, runtimegrpc.MaxPrivateConcurrentStreams)
		}
		*entry.into = uint32(parsed)
	}
	return limits.withDefaults(), nil
}
