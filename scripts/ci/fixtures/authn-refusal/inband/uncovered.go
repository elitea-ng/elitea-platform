// Package fixture: the in-band AUTHENTICATION_FAILED code without a signal.
package fixture

import (
	"context"

	runtimev1 "example.invalid/gen/go/elitea/runtime/v1"
)

// Server is a runtime server.
type Server struct{}

// Claim refuses a workload whose session is not accepted.
func (s *Server) Claim(ctx context.Context, accepted bool) runtimev1.RuntimeErrorCodeV1 {
	if !accepted {
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED
	}
	return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_UNSPECIFIED
}
