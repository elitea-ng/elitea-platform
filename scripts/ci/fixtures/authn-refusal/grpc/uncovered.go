// Package fixture: a gRPC Unauthenticated writer without a signal.
package fixture

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Server is a gRPC server.
type Server struct{}

// Get refuses a call without a verified peer.
func (s *Server) Get(ctx context.Context, verified bool) error {
	if !verified {
		return status.Error(codes.Unauthenticated, "a verified peer is required")
	}
	return nil
}
