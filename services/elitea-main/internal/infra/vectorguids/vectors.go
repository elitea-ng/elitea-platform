package vectorguids

import (
	"context"

	"google.golang.org/grpc"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

// Vectors is the part of elitea-vector that the move uses. It is the
// administrator identity's connection (gRPC over mutual TLS); the generated
// client has all five calls.
type Vectors interface {
	ListOldKeyProjects(ctx context.Context, in *vectorv1.ListOldKeyProjectsRequest, opts ...grpc.CallOption) (*vectorv1.ListOldKeyProjectsResponse, error)
	ListOldKeyGroups(ctx context.Context, in *vectorv1.ListOldKeyGroupsRequest, opts ...grpc.CallOption) (*vectorv1.ListOldKeyGroupsResponse, error)
	RewriteKeys(ctx context.Context, in *vectorv1.RewriteKeysRequest, opts ...grpc.CallOption) (*vectorv1.RewriteKeysResponse, error)
	PurgeKeyCopies(ctx context.Context, in *vectorv1.PurgeKeyCopiesRequest, opts ...grpc.CallOption) (*vectorv1.PurgeKeyCopiesResponse, error)
	DropOldKeys(ctx context.Context, in *vectorv1.DropOldKeysRequest, opts ...grpc.CallOption) (*vectorv1.DropOldKeysResponse, error)
}
