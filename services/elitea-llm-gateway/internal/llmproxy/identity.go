package llmproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// signaturePrefix is the scheme prefix of every identity signature value.
const signaturePrefix = "sha256="

// Signed internal identity headers forwarded by elitea-main. The gateway trusts
// these only because the hop is mTLS-internal (design §2, §6.1); the HMAC
// signature is defense-in-depth so a header that leaks onto the internal
// network without the shared secret cannot forge a project identity. These
// mirror elitea-main/internal/llmproxy/identity.go (a separate module).
const (
	headerProjectID = "X-Elitea-Project-Id"
	headerUserID    = "X-Elitea-User-Id"
	headerTenantID  = "X-Elitea-Tenant-Id"
	// headerExecutionID names the runtime execution this request was made
	// FROM — the value elitea_runtime.execution_jobs is keyed by. It is what
	// gives the request log and the usage ledger an AGENT dimension, and it is
	// an execution id rather than an agent id on purpose: the runtime already
	// mints it, it is stable across retries of the same turn, and resolving it
	// to an agent at READ time keeps the two project columns on execution_jobs
	// out of the log (see elitea-main internal/infra/db/repos/analytics.go).
	//
	// It is part of the SIGNED tuple under v2. See signatureVersionV2.
	headerExecutionID = "X-Elitea-Execution-Id"
	// headerAssembler names who built the request (ADR-0058 E1.19): "worker"
	// or "engine:<id>". It is read ONLY after a v3 verification; under v1/v2
	// the assembler is empty whatever this header says.
	headerAssembler = "X-Elitea-Assembler"
	// headerSignature carries "sha256=<hex>" over the canonical identity tuple.
	headerSignature = "X-Elitea-Identity-Signature"
)

// The canonical string is prefixed with a scheme VERSION so it can be rotated
// without ambiguity, and this is the rotation the prefix was put there for.
//
// v1 signs (project, user, tenant). v2 signs (project, user, tenant, execution).
//
// BOTH ARE ACCEPTED, and they have to be: the canonical string is duplicated
// across two independently deployed Go modules — this file and elitea-main's
// internal/llmproxy/identity.go — so during any rolling deploy an edge signing
// one scheme talks to a gateway verifying the other. Changing the string in
// place would have failed EVERY request in both directions for the length of
// the rollout.
//
// The edge signs v2 only when it actually has an execution id, and v1 (byte
// for byte what it signed before) otherwise. So existing traffic — chat, the
// SDK, every /llm caller that is not a runtime execution — keeps producing a
// signature an OLD gateway still accepts, and only the new agent-tagged
// requests require a new gateway. That makes the deploy order "gateway first"
// rather than a hard cutover.
//
// A v1 signature is accepted ONLY when no execution-id header is present. A v1
// canonical string does not cover the execution id, so accepting one alongside
// the header would let anything that could replay a captured v1 tuple attach an
// arbitrary execution id to it — and the whole point of putting the id in the
// signed tuple is that it cannot be attached by the caller.
//
// v3 (ADR-0058 E1.19, #2567) signs (project, user, tenant, execution,
// assembler). elitea-main signs it exactly when a verified peer assembled the
// request (the worker, an engine); everything else stays v1/v2. A v3
// signature is accepted only with a NON-EMPTY assembler header; a request
// verified under v1 or v2 has no assembler.
const (
	signatureVersionV1 = "v1"
	signatureVersionV2 = "v2"
	signatureVersionV3 = "v3"
)

// identity is the resolved edge identity carried on an inbound gateway request.
// projectID is the Bifrost virtual-key value (a resolved, non-secret handle —
// never the raw Elitea key; design §2, §6.1).
type identity struct {
	projectID string
	userID    string
	tenantID  string
	// executionID is the runtime execution this request belongs to, empty for
	// every request that is not made from one.
	executionID string
	// assembler is set only on an identity verified under v3.
	assembler string
}

// identityFromHeaders reads the forwarded identity headers off an inbound
// request. It does not validate the signature; callers use verifySignature for
// that.
func identityFromHeaders(h http.Header) identity {
	return identity{
		projectID:   h.Get(headerProjectID),
		userID:      h.Get(headerUserID),
		tenantID:    h.Get(headerTenantID),
		executionID: h.Get(headerExecutionID),
	}
}

// canonical returns the deterministic string signed by the HMAC under version.
// Newline separation with a version prefix prevents field-concatenation
// ambiguity (e.g. project "1"+user "2" colliding with project "12"). MUST match
// the edge.
//
// The v1 string is UNCHANGED — it must stay byte-identical, because an edge
// that has not been redeployed is still producing signatures over it.
func (id identity) canonical(version string) string {
	base := version + "\n" + id.projectID + "\n" + id.userID + "\n" + id.tenantID
	switch version {
	case signatureVersionV2:
		return base + "\n" + id.executionID
	case signatureVersionV3:
		return base + "\n" + id.executionID + "\n" + id.assembler
	}
	return base
}

// sign returns the "sha256=<hex>" signature of the identity under secret, using
// v2 when an execution id is present and v1 when it is not.
func (id identity) sign(secret []byte) string {
	return id.signVersion(secret, id.signatureVersion())
}

// signatureVersion is the scheme this identity signs under: v2 exactly when
// there is an execution id to cover, v1 otherwise.
func (id identity) signatureVersion() string {
	if id.assembler != "" {
		return signatureVersionV3
	}
	if id.executionID != "" {
		return signatureVersionV2
	}
	return signatureVersionV1
}

func (id identity) signVersion(secret []byte, version string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(id.canonical(version)))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// verifySignature reports whether the identity headers on h carry a valid
// signature under secret. It fails closed: an EMPTY secret refuses every
// request, because there is nothing to verify against and the identity
// headers select a tenant's provider credentials and budget. There is no
// "verification disabled" mode; startupIdentityCheck refuses to start the
// gateway without a strong secret, so this branch only guards a Handler built
// without one. Returns false, too, when the signature header is absent or
// does not match.
//
// It accepts BOTH schemes during a rolling deploy, with the asymmetry the
// version block above states: v2 always, v1 only when the request carries no
// execution-id header.
func verifySignature(h http.Header, secret []byte) bool {
	_, ok := verifyIdentity(h, secret)
	return ok
}

// verifyIdentity is verifySignature that also returns the verified
// assembler: the X-Elitea-Assembler value when the tuple verified under v3,
// "" when it verified under v1 or v2.
func verifyIdentity(h http.Header, secret []byte) (string, bool) {
	assembler, reason := checkIdentity(h, secret)
	return assembler, reason == ""
}

// errUserUnreadable marks a user id that is present and is not the canonical
// GUID of a user.
var errUserUnreadable = errors.New("llmproxy: the user id is not the GUID of a user")

// userFromText reads the user of an identity. Empty text is a request that
// has no user (a platform or service call): the zero id and no error. A
// canonical GUID is that user. Any other text, an old number, upper case and
// the nil GUID included, is errUserUnreadable: it is never read as "no user",
// because the caller said there is one.
func userFromText(text string) (objectids.UserID, error) {
	if text == "" {
		return objectids.UserID{}, nil
	}
	user, err := objectids.ParseUserID(text)
	if err != nil || !user.Valid() {
		return objectids.UserID{}, errUserUnreadable
	}
	return user, nil
}

// checkIdentity verifies the identity headers on h under secret: the
// verified assembler and "" when they verify, else the reason of the refusal
// (the closed set of signalpub.EdgeReason*, the label of the refusal's
// security signal, ADR-0058 E2.4c): signature_missing, scheme_unsupported (a
// value that is not sha256=, or a v1 signature next to an execution id it
// does not cover), signature_invalid (no secret, or no scheme matched) or
// user_id_unreadable (the signature verifies and the user header is not the
// GUID of a user).
// The refusal and its reason come from this one path.
func checkIdentity(h http.Header, secret []byte) (string, string) {
	assembler, reason := checkSignature(h, secret)
	if reason != "" {
		return "", reason
	}
	// The signature covers the user header, so a header that is not a GUID was
	// signed by the edge as it is: refuse it, do not drop it. A request that
	// carries no user header is a call without a user and is not refused.
	if _, err := userFromText(h.Get(headerUserID)); err != nil {
		return "", signalpub.EdgeReasonUserUnreadable
	}
	return assembler, ""
}

// checkSignature is the signature part of checkIdentity.
func checkSignature(h http.Header, secret []byte) (string, string) {
	got := h.Get(headerSignature)
	switch {
	case got == "":
		return "", signalpub.EdgeReasonSignatureMissing
	case !strings.HasPrefix(got, signaturePrefix):
		return "", signalpub.EdgeReasonSchemeUnsupported
	case len(secret) == 0:
		return "", signalpub.EdgeReasonSignatureInvalid
	}
	id := identityFromHeaders(h)
	if assembler := h.Get(headerAssembler); assembler != "" {
		v3 := id
		v3.assembler = assembler
		if hmac.Equal([]byte(got), []byte(v3.signVersion(secret, signatureVersionV3))) {
			return assembler, ""
		}
	}
	if hmac.Equal([]byte(got), []byte(id.signVersion(secret, signatureVersionV2))) {
		return "", ""
	}
	v1 := hmac.Equal([]byte(got), []byte(id.signVersion(secret, signatureVersionV1)))
	if id.executionID != "" {
		// A v1 signature does not cover the execution id. Falling back here
		// would make the id caller-attachable, which is exactly what signing it
		// is for.
		if v1 {
			return "", signalpub.EdgeReasonSchemeUnsupported
		}
		return "", signalpub.EdgeReasonSignatureInvalid
	}
	if v1 {
		return "", ""
	}
	return "", signalpub.EdgeReasonSignatureInvalid
}

// VerifiedAssembler is the assembler of a request whose identity headers h
// verify under secret: non-empty only under a v3 signature. ok is false when
// the tuple does not verify at all.
func VerifiedAssembler(h http.Header, secret []byte) (assembler string, ok bool) {
	return verifyIdentity(h, secret)
}

// SignIdentityHeaders sets the identity headers and HMAC signature on h so
// verifySignature will accept the request. Non-empty projectID, userID,
// tenantID and executionID are set on their respective headers; an empty value
// omits the header. An empty secret sets no signature header, and the
// gateway then refuses the request.
//
// Exported for test-support packages that must forge a signed request without
// going through the real edge (e.g. internal/preflight).
func SignIdentityHeaders(h http.Header, secret []byte, projectID, userID, tenantID, executionID string) {
	SignIdentityHeadersWithAssembler(h, secret, projectID, userID, tenantID, executionID, "")
}

// SignIdentityHeadersWithAssembler is SignIdentityHeaders with an assembler
// (scheme v3 when it is set). Test support, like SignIdentityHeaders.
func SignIdentityHeadersWithAssembler(h http.Header, secret []byte, projectID, userID, tenantID, executionID, assembler string) {
	if assembler != "" {
		h.Set(headerAssembler, assembler)
	}
	if projectID != "" {
		h.Set(headerProjectID, projectID)
	}
	if userID != "" {
		h.Set(headerUserID, userID)
	}
	if tenantID != "" {
		h.Set(headerTenantID, tenantID)
	}
	if executionID != "" {
		h.Set(headerExecutionID, executionID)
	}
	if len(secret) > 0 {
		id := identity{
			projectID:   projectID,
			userID:      userID,
			tenantID:    tenantID,
			executionID: executionID,
			assembler:   assembler,
		}
		h.Set(headerSignature, id.sign(secret))
	}
}
