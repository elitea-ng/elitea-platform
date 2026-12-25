package grpcapi

import (
	"net/http"
	"testing"

	"google.golang.org/grpc/metadata"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
)

// The assembler (ADR-0058 E1.19) reaches the handler from metadata, never
// from the request head, and verifies there only under its v3 signature.
func TestTheAssemblerReachesTheHandlerFromMetadataOnly(t *testing.T) {
	pki := newTestPKI(t)
	secret := []byte("identity-secret")
	type seenCall struct {
		assembler string
		ok        bool
	}
	var seen seenCall
	llm := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.assembler, seen.ok = llmproxy.VerifiedAssembler(r.Header, secret)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := startTestServer(t, pki, llm, nil)
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))

	call := func(assembler string, headAssembler string, tamper string) seenCall {
		seen = seenCall{}
		signed := http.Header{}
		llmproxy.SignIdentityHeadersWithAssembler(signed, secret, "7", "00000000-0000-0000-0000-000000000003", "", "exec-1", assembler)
		pairs := []string{}
		for name, values := range signed {
			for _, value := range values {
				if name == "X-Elitea-Assembler" && tamper != "" {
					value = tamper
				}
				pairs = append(pairs, name, value)
			}
		}
		ctx := metadata.AppendToOutgoingContext(testContext(t), pairs...)
		h := head(http.MethodPost, "/llm/v1/embeddings", "Content-Type", "application/json")
		if headAssembler != "" {
			h = head(http.MethodPost, "/llm/v1/embeddings", "Content-Type", "application/json", "X-Elitea-Assembler", headAssembler)
		}
		if _, err := client.Embeddings(ctx, &gatewayv1.EmbeddingsRequest{Request: &gatewayv1.HttpRequest{Head: h, Body: []byte(`{}`)}}); err != nil {
			t.Fatal(err)
		}
		return seen
	}

	if got := call("worker", "", ""); got != (seenCall{"worker", true}) {
		t.Fatalf("worker: %+v", got)
	}
	if got := call("engine:deepwiki", "", ""); got != (seenCall{"engine:deepwiki", true}) {
		t.Fatalf("engine: %+v", got)
	}
	// A v2 tuple with an assembler in the request head: the head value is
	// dropped and the tuple verifies with no assembler.
	if got := call("", "worker", ""); got != (seenCall{"", true}) {
		t.Fatalf("head assembler: %+v", got)
	}
	// A changed assembler fails the signature.
	if got := call("engine:deepwiki", "", "worker"); got.ok {
		t.Fatalf("a changed assembler verified: %+v", got)
	}
}
