package grpcapi

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/credentialgrant"
)

// The credential grant of a GatewayService call rides the request context to
// the credential resolver, unchanged, and never becomes a header (issue
// #2974).
func TestNewRequestCarriesTheCredentialGrant(t *testing.T) {
	head := &gatewayv1.HttpRequestHead{Method: "POST", Path: "/llm/v1/chat/completions",
		Headers: []*gatewayv1.HttpHeader{{Name: "X-Elitea-Credential-Grant", Values: []string{"from-the-head"}}}}
	grant := "AQAAAZ" + strings.Repeat("x", 92)

	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(credentialgrant.MetadataKey, grant))
	req, err := newRequest(ctx, routeChat, head, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := credentialgrant.FromContext(req.Context()); got != grant {
		t.Fatalf("grant on the request context = %q, want the metadata value byte for byte", got)
	}

	// A grant in the request head is caller data: it never reaches the
	// context.
	req, err = newRequest(context.Background(), routeChat, head, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := credentialgrant.FromContext(req.Context()); got != "" {
		t.Fatalf("a header became the grant: %q", got)
	}

	for name, md := range map[string]metadata.MD{
		"repeated": metadata.Pairs(credentialgrant.MetadataKey, grant, credentialgrant.MetadataKey, grant),
		"too long": metadata.Pairs(credentialgrant.MetadataKey, strings.Repeat("a", credentialgrant.MaxEncodedBytes+1)),
		"control":  metadata.Pairs(credentialgrant.MetadataKey, "abc\x00def"),
	} {
		_, err := newRequest(metadata.NewIncomingContext(context.Background(), md), routeChat, head, nil, 0)
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s grant: err = %v, want InvalidArgument", name, err)
		}
	}
}

// The scope token (issue #3501) rides beside the grant, byte for byte. A
// call without one (an elitea-main of the release before) carries none.
func TestNewRequestCarriesTheScopeToken(t *testing.T) {
	head := &gatewayv1.HttpRequestHead{Method: "POST", Path: "/llm/v1/chat/completions"}
	token := strings.Repeat("s", 80)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(credentialgrant.ScopeMetadataKey, token))
	req, err := newRequest(ctx, routeChat, head, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := credentialgrant.ScopeTokenFromContext(req.Context()); got != token {
		t.Fatalf("token on the request context = %q, want the metadata value", got)
	}
	req, err = newRequest(metadata.NewIncomingContext(context.Background(), metadata.MD{}), routeChat, head, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := credentialgrant.ScopeTokenFromContext(req.Context()); got != "" {
		t.Fatalf("token without metadata = %q", got)
	}
	for name, md := range map[string]metadata.MD{
		"repeated": metadata.Pairs(credentialgrant.ScopeMetadataKey, token, credentialgrant.ScopeMetadataKey, token),
		"too long": metadata.Pairs(credentialgrant.ScopeMetadataKey, strings.Repeat("a", credentialgrant.MaxScopeEncodedBytes+1)),
		"control":  metadata.Pairs(credentialgrant.ScopeMetadataKey, "abc\ndef"),
	} {
		_, err := newRequest(metadata.NewIncomingContext(context.Background(), md), routeChat, head, nil, 0)
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s token: err = %v, want InvalidArgument", name, err)
		}
	}
}
