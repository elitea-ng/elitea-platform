package grpcapi

// The desktop assembler (ADR-0058 E9.11a #2573) over the bridge: the device,
// key, signature and part kinds reach the handler from metadata only, and a
// request built with the shared desktop vector is attested there.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"

	"google.golang.org/grpc/metadata"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
)

type desktopVector struct {
	PublicKey       string `json:"public_key"`
	DeviceID        string `json:"device_id"`
	ExecutionID     string `json:"execution_id"`
	Body            string `json:"body"`
	PartKindsHeader string `json:"part_kinds_header"`
	Signature       string `json:"signature"`
}

func readDesktopVector(t *testing.T) desktopVector {
	t.Helper()
	raw, err := os.ReadFile("../../../../conformance/nativeclient/assembler-signature.json")
	if err != nil {
		t.Fatalf("the shared desktop vector must exist: %v", err)
	}
	var v desktopVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestADesktopRequestIsAttestedOverTheBridgeFromMetadataOnly(t *testing.T) {
	v := readDesktopVector(t)
	pki := newTestPKI(t)
	secret := []byte("identity-secret")
	type seenCall struct {
		attestation llmproxy.Attestation
		result      string
		ok          bool
	}
	var seen seenCall
	llm := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen.attestation, seen.result, seen.ok = llmproxy.VerifyDesktopRequest(r.Header, secret, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := startTestServer(t, pki, llm, nil)
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))

	call := func(inMetadata bool, body string) seenCall {
		seen = seenCall{}
		signed := http.Header{}
		llmproxy.SignIdentityHeadersWithAssembler(signed, secret, "7", "00000000-0000-0000-0000-000000000003", "", v.ExecutionID, llmproxy.AssemblerDesktopPrefix+v.DeviceID)
		desktop := []string{
			"X-Elitea-Assembler-Device", v.DeviceID, "X-Elitea-Assembler-Key", v.PublicKey,
			"X-Elitea-Assembler-Signature", v.Signature, "X-Elitea-Part-Kinds", v.PartKindsHeader,
		}
		var pairs []string
		for name, values := range signed {
			for _, value := range values {
				pairs = append(pairs, name, value)
			}
		}
		h := head(http.MethodPost, "/llm/v1/chat/completions", "Content-Type", "application/json")
		if inMetadata {
			pairs = append(pairs, desktop...)
		} else {
			h = head(http.MethodPost, "/llm/v1/chat/completions", append([]string{"Content-Type", "application/json"}, desktop...)...)
		}
		ctx := metadata.AppendToOutgoingContext(testContext(t), pairs...)
		stream, err := client.ChatCompletions(ctx, &gatewayv1.ChatCompletionsRequest{Request: &gatewayv1.HttpRequest{Head: h, Body: []byte(body)}})
		if err != nil {
			t.Fatal(err)
		}
		readStream(t, func() (*gatewayv1.ResponseFrame, error) {
			m, err := stream.Recv()
			return m.GetFrame(), err
		})
		return seen
	}

	got := call(true, v.Body)
	if !got.ok || got.result != "ok" || !got.attestation.Verified || got.attestation.Device != v.DeviceID ||
		len(got.attestation.PartKinds) != 4 || got.attestation.PartKinds[3] != "tool_result" {
		t.Fatalf("metadata: %+v", got)
	}
	// The same values in the request head are dropped: no key reaches the
	// handler, so nothing is attested.
	if got := call(false, v.Body); !got.ok || got.result != "missing" || got.attestation.Verified {
		t.Fatalf("head: %+v", got)
	}
	// A captured signature with another body does not verify.
	if got := call(true, v.Body+" "); got.result != "invalid" || got.attestation.Verified {
		t.Fatalf("another body: %+v", got)
	}
}
