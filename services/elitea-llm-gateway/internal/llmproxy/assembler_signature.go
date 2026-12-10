package llmproxy

// The desktop assembler signature (ADR-0058 §3, stories E9.11a #2573 and
// E9.11b #2703).
//
// A signed desktop build signs each local-turn model request with the
// Ed25519 key it registered for its device (E9.10a #2556, E9.10b #2702).
// elitea-main, on its public /llm route, reads the device's registered key
// from its own key store and sends it with the signature and the part kinds
// as gRPC metadata, under an identity tuple signed v3 with the assembler
// `desktop:<device id>` (elitea-main internal/llmproxy/desktop_assembler.go).
//
// The gateway trusts the key only because it arrived under that verified
// tuple: it holds no key store of its own. For such a request it rebuilds
//
//	elitea-assembler-v1\n<device id>\n<execution id>\n<hex SHA-256 of the body>\n<part kinds>
//
// from the device id of the tuple's assembler, the tuple's execution id, the
// exact body bytes it received and the part kinds, and checks the signature
// with ed25519.Verify. The result is an Attestation on the request context:
// verified or not, the device, the claimed part kinds. Each check counts in
// gateway_assembler_signature_total{result} (ok, missing, invalid, no_key).
//
// Attested is not trusted. `desktop:<id>` is never a trusted assembler
// (classifyAssembler): a verified signature only proves that the binary
// holding the device's key built the request, not who wrote its text, so the
// typing of E9.11b honours its envelopes and tool results with the origin
// client_attested, never server. A request whose signature is missing,
// malformed or does not verify is the caller's text, exactly as before.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// The desktop assembler headers, read only beside a verified
// `desktop:<device id>` tuple (bridge.go takes them from metadata only).
const (
	headerPartKinds          = "X-Elitea-Part-Kinds"
	headerAssemblerSignature = "X-Elitea-Assembler-Signature"
	headerAssemblerDevice    = "X-Elitea-Assembler-Device"
	headerAssemblerKey       = "X-Elitea-Assembler-Key"
)

// AssemblerDesktopPrefix starts a desktop assembler: "desktop:<device id>".
const AssemblerDesktopPrefix = "desktop:"

// assemblerSignatureContext is the first line of the signed string.
const assemblerSignatureContext = "elitea-assembler-v1"

// maxPartKinds bounds the part kinds read from one request.
const maxPartKinds = 16 << 10

// The results of a signature check (metrics.AssemblerSignatureResults).
const (
	signatureOK      = "ok"
	signatureMissing = "missing"
	signatureInvalid = "invalid"
	signatureNoKey   = "no_key"
)

// contextKeyAttestation carries the Attestation set by attestDesktop.
const contextKeyAttestation schemas.BifrostContextKey = "elitea-assembler-attestation"

// Attestation is the result of checking a desktop request's signature.
type Attestation struct {
	// Device is the device id of the verified desktop tuple.
	Device string
	// Verified is true only for a signature that verified over this
	// request's body, execution id, device and part kinds.
	Verified bool
	// PartKinds are the kinds the desktop signed for its messages, one per
	// message in order (the count is checked): the gateway types each
	// message by its kind (chatSignedKinds, SplitInputAttested).
	PartKinds []string
}

// AttestationFromContext is the Attestation attestDesktop put on ctx; the
// zero value (not verified) when there is none.
func AttestationFromContext(ctx context.Context) Attestation {
	if ctx == nil {
		return Attestation{}
	}
	a, _ := ctx.Value(contextKeyAttestation).(Attestation)
	return a
}

// desktopDevice is the device id of a desktop assembler, "" for any other.
func desktopDevice(a Assembler) string {
	device, ok := strings.CutPrefix(a.Name, AssemblerDesktopPrefix)
	if !ok {
		return ""
	}
	return device
}

// attestDesktop checks the signature of a request whose verified assembler
// is a desktop and puts the Attestation on ctx. body is the exact request
// body. Any other request is left as it is.
func (h *Handler) attestDesktop(ctx *schemas.BifrostContext, hdr http.Header, body []byte) {
	a, result, ok := desktopAttestation(AssemblerFromContext(ctx), hdr, body)
	if !ok {
		return
	}
	metrics.AssemblerSignature.Inc(result)
	ctx.SetValue(contextKeyAttestation, a)
}

// VerifyDesktopRequest is the Attestation of a request whose identity
// headers h verify under secret with a desktop assembler, and the result of
// its signature check over body; ok is false for any other request (no
// desktop tuple, or a tuple that does not verify). It runs the handler's
// own check (desktopAttestation) without the counter, for the transport's
// tests.
func VerifyDesktopRequest(h http.Header, secret, body []byte) (a Attestation, result string, ok bool) {
	value, verified := verifyIdentity(h, secret)
	if !verified {
		return Attestation{}, "", false
	}
	return desktopAttestation(classifyAssembler(value, nil), h, body)
}

// desktopAttestation is the signature check of a request whose verified
// assembler is a, over body; ok is false when a is not a desktop.
func desktopAttestation(a Assembler, hdr http.Header, body []byte) (Attestation, string, bool) {
	device := desktopDevice(a)
	if device == "" {
		return Attestation{}, "", false
	}
	att, result := checkAssemblerSignature(hdr, device, body)
	return att, result, true
}

// checkAssemblerSignature checks the signature on hdr for device over body;
// hdr's identity tuple has verified (buildContext), so its execution id is
// the signed one.
func checkAssemblerSignature(hdr http.Header, device string, body []byte) (Attestation, string) {
	a := Attestation{Device: device}
	signature, kinds := singleHeader(hdr, headerAssemblerSignature), singleHeader(hdr, headerPartKinds)
	if signature == "" || kinds == "" {
		return a, signatureMissing
	}
	key, err := base64.RawURLEncoding.DecodeString(singleHeader(hdr, headerAssemblerKey))
	if err != nil || len(key) != ed25519.PublicKeySize || singleHeader(hdr, headerAssemblerDevice) != device {
		return a, signatureNoKey
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize || len(kinds) > maxPartKinds {
		return a, signatureInvalid
	}
	parts := strings.Split(kinds, ",")
	for _, p := range parts {
		if !claimablePartKind(p) {
			return a, signatureInvalid
		}
	}
	sum := sha256.Sum256(body)
	signed := assemblerSignatureContext + "\n" + device + "\n" + hdr.Get(headerExecutionID) + "\n" +
		hex.EncodeToString(sum[:]) + "\n" + kinds
	if !ed25519.Verify(ed25519.PublicKey(key), []byte(signed), sig) {
		return a, signatureInvalid
	}
	// One kind per message, in order: the gateway types each message by its
	// signed kind (SplitInputAttested), so a list that does not match the
	// messages cannot be read.
	var messages struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(body, &messages) != nil || len(messages.Messages) != len(parts) {
		return a, signatureInvalid
	}
	a.Verified, a.PartKinds = true, parts
	return a, signatureOK
}

// claimablePartKind reports a part kind a desktop may claim.
func claimablePartKind(kind string) bool {
	switch kind {
	case "user_turn", "tool_result", "envelope":
		return true
	}
	return false
}

// singleHeader is the one value of name, "" when absent or repeated.
func singleHeader(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}
