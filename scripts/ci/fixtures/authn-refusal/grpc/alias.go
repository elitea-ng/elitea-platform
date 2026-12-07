// Package fixture: grpc/codes imported under another name.
package fixture

import (
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Refuse answers Unauthenticated through the alias.
func Refuse() error {
	return status.Error(grpccodes.Unauthenticated, "a verified peer is required")
}
