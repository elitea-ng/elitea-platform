package llmproxy

import (
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/llmproxytest"
)

// ResolveModelRows carries the project and the rows to the gateway and gives
// back the losers with their winners (issue 4905).
func TestGatewayClient_ResolveModelRowsAnswersTheLosers(t *testing.T) {
	backend := llmproxytest.Start(t, http.NotFoundHandler())
	var asked *gatewayv1.ResolveModelRowsRequest
	backend.AnswerModelRows(func(in *gatewayv1.ResolveModelRowsRequest) (*gatewayv1.ResolveModelRowsResponse, error) {
		asked = in
		return &gatewayv1.ResolveModelRowsResponse{Known: true, Shadowed: []*gatewayv1.ModelRowResolution{{RowId: "loser", ResolvesTo: "winner"}}}, nil
	})
	got, err := gatewayTo(t, backend, "").ResolveModelRows(t.Context(), "project-1", []string{"winner", "loser"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["loser"] != "winner" {
		t.Fatalf("answer = %v, want loser -> winner", got)
	}
	if asked.GetProjectId() != "project-1" || len(asked.GetRowIds()) != 2 {
		t.Fatalf("the gateway was asked %v", asked)
	}
}

// A gateway of an earlier release answers UNIMPLEMENTED, and a gateway that
// could not read the rows says known=false: neither is an error, and neither
// marks a row.
func TestGatewayClient_ResolveModelRowsSaysNothingWhenTheGatewayCannot(t *testing.T) {
	older := llmproxytest.Start(t, http.NotFoundHandler()) // no AnswerModelRows: UNIMPLEMENTED
	got, err := gatewayTo(t, older, "").ResolveModelRows(t.Context(), "project-1", []string{"r"})
	if err != nil || got != nil {
		t.Fatalf("an older gateway answered %v, %v; want nil and no error", got, err)
	}

	unreadable := llmproxytest.Start(t, http.NotFoundHandler())
	unreadable.AnswerModelRows(func(*gatewayv1.ResolveModelRowsRequest) (*gatewayv1.ResolveModelRowsResponse, error) {
		return &gatewayv1.ResolveModelRowsResponse{Known: false, Shadowed: []*gatewayv1.ModelRowResolution{{RowId: "r", ResolvesTo: "w"}}}, nil
	})
	got, err = gatewayTo(t, unreadable, "").ResolveModelRows(t.Context(), "project-1", []string{"r"})
	if err != nil || got != nil {
		t.Fatalf("an unread project answered %v, %v; want nil and no error", got, err)
	}
}

// Any other failure is an error: the catalogue logs it and serves unmarked.
func TestGatewayClient_ResolveModelRowsReportsOtherFailures(t *testing.T) {
	backend := llmproxytest.Start(t, http.NotFoundHandler())
	backend.AnswerModelRows(func(*gatewayv1.ResolveModelRowsRequest) (*gatewayv1.ResolveModelRowsResponse, error) {
		return nil, status.Error(codes.Unavailable, "draining")
	})
	if _, err := gatewayTo(t, backend, "").ResolveModelRows(t.Context(), "project-1", []string{"r"}); err == nil {
		t.Fatal("an unavailable gateway answered without an error")
	}
}
