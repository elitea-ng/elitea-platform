package main

import (
	"context"
	"log/slog"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	desktopopsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopops"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

// desktopProviderTools runs a desktop local turn's provider toolkit tool
// (#4015) through the provider bridge's in-process runner over the public
// handler, with the facades the worker's bridge routes to.
type desktopProviderTools struct {
	server *internaltoolgrpc.Server
}

// newDesktopProviderTools is the adapter the remote toolkit route binds, or
// nil when the runner cannot be built.
func newDesktopProviderTools(publicHandler http.Handler, logger *slog.Logger) desktopopsapi.ProviderToolCaller {
	server, err := internaltoolgrpc.NewServer(publicHandler, logger)
	if err != nil {
		logger.Warn("desktop provider tools are not served", "err", err)
		return nil
	}
	server.WithProviderFacades(agentProviderFacades()...)
	return desktopProviderTools{server: server}
}

func (d desktopProviderTools) IsProviderToolkitType(toolkitType string) bool {
	return d.server.IsProviderToolkitType(toolkitType)
}

func (d desktopProviderTools) CallProviderTool(ctx context.Context, call desktopopsapi.ProviderToolCall) (desktopopsapi.ProviderToolAnswer, error) {
	result, err := d.server.CallProviderTool(ctx, call.Bearer, internaltoolgrpc.ProviderToolCall{
		ProjectID: call.ProjectID, ToolkitID: call.ToolkitID, Tool: call.Tool,
		Arguments: call.Arguments, RequestID: call.RequestID,
	})
	if err != nil {
		return desktopopsapi.ProviderToolAnswer{}, providerRefusal(err)
	}
	return desktopopsapi.ProviderToolAnswer{OK: result.GetOk(), Result: result.GetResult(), Truncated: result.GetTruncated()}, nil
}

// providerRefusal maps the bridge's gRPC status to the HTTP status the route
// answers with, keeping the sentence.
func providerRefusal(err error) *desktopopsapi.ProviderToolRefusal {
	answer, _ := status.FromError(err)
	httpStatus := http.StatusBadGateway
	switch answer.Code() {
	case codes.PermissionDenied, codes.Unauthenticated:
		// Unauthenticated too: the route already authenticated this caller,
		// so a credential refused further in (and signalled where it was
		// decided) is a refusal of this call, not a sign-in to retry.
		httpStatus = http.StatusForbidden
	case codes.NotFound:
		httpStatus = http.StatusNotFound
	case codes.InvalidArgument:
		httpStatus = http.StatusBadRequest
	case codes.FailedPrecondition:
		httpStatus = http.StatusUnprocessableEntity
	case codes.Unavailable, codes.ResourceExhausted:
		httpStatus = http.StatusServiceUnavailable
	case codes.DeadlineExceeded, codes.Canceled:
		httpStatus = http.StatusGatewayTimeout
	}
	return &desktopopsapi.ProviderToolRefusal{HTTPStatus: httpStatus, Message: answer.Message()}
}
