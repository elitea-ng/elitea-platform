// Package fixture: the same in-band code, with a signal raised through a
// helper of the package (the scan follows calls through the package).
package fixture

import (
	"context"

	runtimev1 "example.invalid/gen/go/elitea/runtime/v1"
	"example.invalid/internal/runtimesignal"
)

// Server is a runtime server.
type Server struct{ refusals runtimesignal.Sink }

func (s *Server) refused(ctx context.Context, rpc string) {
	runtimesignal.Emit(ctx, s.refusals, runtimesignal.PlaneControl, "svc", rpc, runtimesignal.ReasonWorkloadSessionNotAccepted, "")
}

// Claim refuses a workload whose session is not accepted.
func (s *Server) Claim(ctx context.Context, accepted bool) runtimev1.RuntimeErrorCodeV1 {
	if !accepted {
		s.refused(ctx, "Claim")
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED
	}
	return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSPECIFIED
}
