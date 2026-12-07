// Package fixture: the same gRPC Unauthenticated writer with a signal call.
package fixture

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"example.invalid/internal/runtimesignal"
)

// Server is a gRPC server.
type Server struct{ refusals runtimesignal.Sink }

// Get refuses a call without a verified peer.
func (s *Server) Get(ctx context.Context, verified bool) error {
	if !verified {
		runtimesignal.Emit(ctx, s.refusals, runtimesignal.PlaneControl, "svc", "Get", runtimesignal.ReasonPeerUnverified, "")
		return status.Error(codes.Unauthenticated, "a verified peer is required")
	}
	return nil
}
