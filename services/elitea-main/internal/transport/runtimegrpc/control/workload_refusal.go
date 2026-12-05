package control

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
)

// workloadRefusal is how every control RPC answers a workload it did not
// authorize. The request is refused either way and has done nothing. Only a
// session registry that could not be read because the database is restarting
// or recovering is answered retryable DEPENDENCY_UNAVAILABLE, so the Worker
// retries within its lease; an unknown, expired, revoked or foreign session
// stays AUTHENTICATION_FAILED, not retryable (FU-275).
func workloadRefusal(err error) (runtimev1.RuntimeErrorCodeV1, string, bool) {
	if workloadauth.SessionStoreUnavailable(err) {
		return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE, "The workload session store is temporarily unavailable.", true
	}
	return runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED, "The workload session is not accepted.", false
}

// workloadRefusalStatus is workloadRefusal for the RPCs that answer with a
// gRPC status: Unavailable is gRPC's retryable code, Unauthenticated is not.
func workloadRefusalStatus(err error) error {
	if workloadauth.SessionStoreUnavailable(err) {
		return status.Error(codes.Unavailable, "The workload session store is temporarily unavailable.")
	}
	return status.Error(codes.Unauthenticated, "The workload session is not accepted.")
}

// controlService is the gRPC service every control RPC belongs to.
var controlService = runtimev1.RuntimeControlService_ServiceDesc.ServiceName

// WithRefusalSignals gives the server the sink of its authentication
// refusals (ADR-0058 E2.4b, #2361): every answer of Unauthenticated or
// AUTHENTICATION_FAILED to a workload hands one runtimesignal.Refusal to
// sink. Nil sends nothing. The sink never blocks: the answer, its status and
// its timing are the same with or without it.
func (s *Server) WithRefusalSignals(sink runtimesignal.Sink) *Server {
	s.refusals = sink
	return s
}

// refused reports one authentication refusal of rpc.
func (s *Server) refused(ctx context.Context, rpc string, reason runtimesignal.Reason, executionID string) {
	runtimesignal.Emit(ctx, s.refusals, runtimesignal.PlaneControl, controlService, rpc, reason, executionID)
}

// workloadRefusal (the method) is the package's workloadRefusal for rpc,
// with the signal (same name, so the authorization-caller gate of
// workload_refusal_test.go reads it as the shared rule): the
// non-retryable branch reports workload_session_not_accepted; an unreadable
// session registry (retryable) reports nothing. executionID is the
// execution the request named (unverified; empty when it names none).
func (s *Server) workloadRefusal(ctx context.Context, rpc, executionID string, err error) (runtimev1.RuntimeErrorCodeV1, string, bool) {
	code, message, retryable := workloadRefusal(err)
	if !workloadauth.SessionStoreUnavailable(err) {
		s.refused(ctx, rpc, runtimesignal.ReasonWorkloadSessionNotAccepted, executionID)
	}
	return code, message, retryable
}

// workloadRefusalStatus (the method) is the package's
// workloadRefusalStatus for rpc, with the signal (as the workloadRefusal
// method).
func (s *Server) workloadRefusalStatus(ctx context.Context, rpc, executionID string, err error) error {
	if !workloadauth.SessionStoreUnavailable(err) {
		s.refused(ctx, rpc, runtimesignal.ReasonWorkloadSessionNotAccepted, executionID)
	}
	return workloadRefusalStatus(err)
}
