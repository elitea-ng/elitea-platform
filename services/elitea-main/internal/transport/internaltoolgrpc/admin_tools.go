package internaltoolgrpc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/assistantguard"
)

// AdminGrantMetadataKey is the gRPC metadata key that carries the admin
// assistant's execution grant credential (ADR-0064 section 4), beside the
// `eio1.` bearer of the run. ListAdminTools and CallAdminTool read it; every
// other method, service and listener of the platform refuses it
// (internal/transport/assistantguard).
const AdminGrantMetadataKey = assistantguard.MetadataKey

// AdminToolExecutor runs the administration tools of one assistant turn: the
// admin MCP's own tools through its own step runner, read only. Main decides
// again at every call from the database.
type AdminToolExecutor interface {
	// RecordRefusal writes the audit row of a call the transport refused before
	// the executor ran: the person of the run's bearer, the tool, the registered
	// code. It never takes the credential.
	RecordRefusal(ctx context.Context, person objectids.UserID, tool string, code string)
	ListAdminTools(ctx context.Context, credential string, person objectids.UserID) (json.RawMessage, error)
	CallAdminTool(
		ctx context.Context, credential string, person objectids.UserID, name string, arguments json.RawMessage,
	) (json.RawMessage, error)
}

// RunActorValidator verifies the `eio1.` bearer of a run and answers the person
// it acts for.
type RunActorValidator interface {
	ValidateRunActorGRPC(ctx context.Context, token string) (objectids.UserID, error)
}

// WithAdminTools attaches the executor of the admin assistant's tools and the
// verifier of the run's bearer. Without both, the two RPCs refuse every call.
func (s *Server) WithAdminTools(executor AdminToolExecutor, runs RunActorValidator) *Server {
	s.adminTools, s.runActors = executor, runs
	return s
}

// ListAdminTools lists the administration tools of the turn.
func (s *Server) ListAdminTools(
	ctx context.Context, _ *runtimev1.AdminToolListRequestV1,
) (*runtimev1.InternalToolListResponseV1, error) {
	credential, person, err := s.adminTurn(ctx, adminListTool)
	if err != nil {
		return nil, err
	}
	result, err := s.adminTools.ListAdminTools(ctx, credential, person)
	if err != nil {
		return nil, s.adminRefusal(ctx, err)
	}
	return &runtimev1.InternalToolListResponseV1{
		Outcome: &runtimev1.InternalToolListResponseV1_ResultJson{ResultJson: result},
	}, nil
}

// CallAdminTool runs one administration tool of the turn.
func (s *Server) CallAdminTool(
	ctx context.Context, request *runtimev1.AdminToolCallRequestV1,
) (*runtimev1.AdminToolCallResponseV1, error) {
	name := request.GetName()
	if name == "" || len(name) > maxNameBytes || !printable(name) {
		return nil, status.Error(codes.InvalidArgument, "name is not a tool name")
	}
	arguments := request.GetArgumentsJson()
	if len(arguments) > maxRequestBytes {
		return nil, status.Errorf(codes.InvalidArgument, "arguments are longer than %d bytes", maxRequestBytes)
	}
	if len(arguments) > 0 && !json.Valid(arguments) {
		return nil, status.Error(codes.InvalidArgument, "arguments are not valid JSON")
	}
	credential, person, err := s.adminTurn(ctx, name)
	if err != nil {
		return nil, err
	}
	result, err := s.adminTools.CallAdminTool(ctx, credential, person, name, arguments)
	if err != nil {
		return nil, s.adminRefusal(ctx, err)
	}
	return &runtimev1.AdminToolCallResponseV1{ResultJson: result}, nil
}

// adminListTool is the tool name of the audit row of a listing.
const adminListTool = "tools/list"

// adminTurn reads the two credentials of a turn from the metadata: the run's
// bearer, which names the person, and the grant credential. A call without
// either, or on a server that has no executor, is refused before anything runs.
// A grant that is absent or not shaped like one is refused after the bearer
// named the person, and leaves its audit row.
func (s *Server) adminTurn(ctx context.Context, tool string) (string, objectids.UserID, error) {
	if s.adminTools == nil || s.runActors == nil {
		return "", objectids.UserID{}, status.Error(codes.FailedPrecondition, "the admin assistant's tools are not configured")
	}
	bearer, err := extractOBOToken(ctx)
	if err != nil {
		return "", objectids.UserID{}, err
	}
	if bearer == "" {
		accesssignal.Emit(ctx, accesssignal.Refusal{
			Kind: accesssignal.KindAuthnFailed, Reason: "authorization_header_malformed", Plane: "bearer_token",
		})
		return "", objectids.UserID{}, status.Error(codes.Unauthenticated, "the run's internal token is required")
	}
	person, err := s.runActors.ValidateRunActorGRPC(ctx, bearer)
	switch {
	case errors.Is(err, auth.ErrCredentialValidationUnavailable):
		return "", objectids.UserID{}, status.Error(codes.Unavailable, "internal OBO liveness store unavailable")
	case err != nil:
		return "", objectids.UserID{}, status.Error(codes.PermissionDenied, "internal OBO token rejected")
	}
	credential, err := grantFromMetadata(ctx)
	if err != nil {
		s.adminTools.RecordRefusal(ctx, person, tool, string(faults.AdminAssistantGrantInvalid))
		return "", objectids.UserID{}, err
	}
	return credential, person, nil
}

// emitGrantRefusal raises the authentication signal of a call whose grant
// credential is absent, repeated or not shaped like a grant: the malformed
// credential the edge's own malformed authorization raises. It names no value.
func emitGrantRefusal(ctx context.Context) {
	accesssignal.Emit(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: "authorization_header_malformed", Plane: "bearer_token",
	})
}

// grantFromMetadata reads the one grant credential of the call.
func grantFromMetadata(ctx context.Context) (string, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	values := md.Get(AdminGrantMetadataKey)
	if len(values) != 1 {
		emitGrantRefusal(ctx)
		return "", status.Error(codes.Unauthenticated, "exactly one admin assistant grant is required")
	}
	credential := strings.TrimSpace(values[0])
	if !assistantgrant.HasPrefix(credential) {
		emitGrantRefusal(ctx)
		return "", status.Error(codes.Unauthenticated, "the admin assistant grant is not a grant credential")
	}
	return credential, nil
}

// adminRefusal answers a refusal of the executor as a PermissionDenied status
// with the refusal trailer (HTTP 403 and a body that carries the registered
// code), and any other error as Unavailable without its text.
func (s *Server) adminRefusal(ctx context.Context, err error) error {
	var refused interface{ RefusalCode() string }
	if errors.As(err, &refused) {
		body, _ := json.Marshal(map[string]string{"code": refused.RefusalCode()})
		return refuse(ctx, 403, body)
	}
	s.logger.ErrorContext(ctx, "an admin assistant tool call failed", "error", err)
	return status.Error(codes.Unavailable, "the admin assistant's tools are unavailable")
}
