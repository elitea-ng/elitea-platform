package storage

// The runtime content plane's authentication refusals (ADR-0058 section 3,
// story E2.4d, issue 3340).
//
// Every RPC of the content service that answers Unauthenticated (a call
// without a verified worker certificate, or without a well-formed execution
// claim) answers it through ContentServer.unauthenticated, which hands one
// runtimesignal.Refusal (plane content) to the server's sink, the same sink
// the control, output and workspace planes use (E2.4b). The sink never
// blocks: the answer, its status, its message and its timing are the same
// with or without it. A server with no sink sends nothing.
//
// The refusal holds the RPC name, a closed reason, the verified peer
// identity and address, and the execution id the scope named (only in the
// form Main mints). Never the claim id, the fence token, the request body or
// any certificate bytes.

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// contentService is the gRPC service every content RPC belongs to.
var contentService = runtimev1.RuntimeContentService_ServiceDesc.ServiceName

// WithRefusalSignals gives the server the sink of its authentication
// refusals (ADR-0058 E2.4d, issue 3340). Nil sends nothing.
func (s *ContentServer) WithRefusalSignals(sink runtimesignal.Sink) *ContentServer {
	s.refusals = sink
	return s
}

// unauthenticated reports one authentication refusal and answers the
// plane's Unauthenticated status. The RPC is the method the gRPC server
// dispatched (contentRPC), else rpc (a shared helper passes ""). The reason
// is peer_unverified when the call carries no verified client certificate,
// else claim_invalid. executionID is the execution the request named
// (unverified; empty when it names none).
func (s *ContentServer) unauthenticated(ctx context.Context, rpc, executionID string) error {
	reason := runtimesignal.ReasonClaimInvalid
	if _, ok := contentPeer(ctx); !ok {
		reason = runtimesignal.ReasonPeerUnverified
	}
	runtimesignal.Emit(ctx, s.refusals, runtimesignal.PlaneContent, contentService, contentRPC(ctx, rpc), reason, executionID)
	return contentStatus(codes.Unauthenticated)
}

// contentRPC is the method name of the content RPC the server dispatched
// (grpc.Method, "/elitea.runtime.v1.RuntimeContentService/GetInput" gives
// GetInput), else fallback: a call outside a gRPC server or of another
// service never names a method the caller chose.
func contentRPC(ctx context.Context, fallback string) string {
	method, ok := grpc.Method(ctx)
	if !ok {
		return fallback
	}
	name, found := strings.CutPrefix(method, "/"+contentService+"/")
	if !found || name == "" || strings.Contains(name, "/") {
		return fallback
	}
	return name
}
