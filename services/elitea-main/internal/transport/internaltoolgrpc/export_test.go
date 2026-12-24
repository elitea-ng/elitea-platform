package internaltoolgrpc

import (
	"context"
	"strconv"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// SetKeepaliveInterval shortens the keepalive for a test and restores it.
func SetKeepaliveInterval(interval time.Duration) (restore func()) {
	previous := keepaliveInterval
	keepaliveInterval = interval
	return func() { keepaliveInterval = previous }
}

// SetProviderPollInterval shortens the provider poll for a test and restores it.
func SetProviderPollInterval(interval time.Duration) (restore func()) {
	previous := providerPollInterval
	providerPollInterval = interval
	return func() { providerPollInterval = previous }
}

// SetProviderMaxWait shortens the provider call's deadline for a test and
// restores it.
func SetProviderMaxWait(wait time.Duration) (restore func()) {
	previous := providerMaxWait
	providerMaxWait = wait
	return func() { providerMaxWait = previous }
}

// CallProviderToolAs runs InvokeProviderTool's call as the caller ctx's gRPC
// metadata names, without a stream.
func (s *Server) CallProviderToolAs(ctx context.Context, call ProviderToolCall) (*runtimev1.ProviderToolResultV1, error) {
	ctx, err := s.withProviderHandler(ctx)
	if err != nil {
		return nil, err
	}
	return s.runProviderTool(ctx, newSender(func(string) error { return nil }), &runtimev1.ProviderToolInvokeRequestV1{
		ProjectId: call.ProjectID.Int64(), ToolkitId: strconv.FormatInt(call.ToolkitID.Int64(), 10),
		ToolName: call.Tool, ToolParamsJson: call.Arguments, RequestId: call.RequestID,
	}, false)
}
