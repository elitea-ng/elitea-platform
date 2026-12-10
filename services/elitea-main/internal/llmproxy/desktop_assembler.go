package llmproxy

// The desktop assembler (ADR-0058 §3, stories E9.11a #2573 and E9.11b #2703).
//
// A signed desktop build signs each local-turn model request with its
// registered assembler key (E9.10b #2702): X-Elitea-Assembler-Signature, an
// Ed25519 signature over the device id, the execution id, the SHA-256 of
// the exact body and the part kinds, beside X-Elitea-Part-Kinds. The gateway
// checks the signature (it holds no key store), so this edge, on the public
// /llm route, hands it what it needs from its OWN records:
//
//   - the assembler `desktop:<device id>` in the signed tuple (scheme v3),
//     where the device is the native session whose anchor token
//     authenticated the call;
//   - X-Elitea-Assembler-Device and X-Elitea-Assembler-Key, the device id
//     and its registered public key, read from the key store
//     (nativeauth.Store.AssemblerKeyByAnchor) through a cache of at most
//     desktopKeyTTL per token id, after this edge checked the signature
//     with that key (a key that does not verify is read again);
//   - the caller's signature and part kinds, unchanged, when their shape is
//     valid.
//
// All four are gRPC metadata of the GatewayService call (gateway_client.go),
// never request-head headers. stripIdentityHeaders removes every inbound
// copy, so a caller can never hand the gateway a key, a device or a
// signature this edge did not set. The gateway trusts the key only because
// it arrived under a verified v3 tuple that names `desktop:<id>`.
//
// What this edge does not do: decide anything. A request this edge marks is
// still the caller's text until the gateway verifies the signature; one that
// verifies is attested, not trusted (the gateway's typing, E9.11b).
//
// Only a chat completion of a native desktop caller (auth.User.NativeClientID
// and TokenID) that sent both headers, whose execution id verified, whose
// device has a registered key and whose signature verifies with it gets the
// mark. Every other request has none of the four
// values: a personal access token, a browser session, a worker or engine
// call (which carry their own assembler) and a desktop without a key.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The desktop assembler headers. The first two are the desktop's (E9.10b);
// the last two only this edge sets.
const (
	HeaderPartKinds          = "X-Elitea-Part-Kinds"
	HeaderAssemblerSignature = "X-Elitea-Assembler-Signature"
	HeaderAssemblerDevice    = "X-Elitea-Assembler-Device"
	HeaderAssemblerKey       = "X-Elitea-Assembler-Key"
)

const (
	// desktopKeyTTL bounds how long a key read stays cached per token id.
	desktopKeyTTL = 60 * time.Second
	// maxDesktopKeyEntries bounds the cache: past it, expired entries go,
	// then the whole cache (a miss only costs one indexed read).
	maxDesktopKeyEntries = 4096
	// maxPartKindsLen bounds the part kinds forwarded: about 1300 parts.
	maxPartKindsLen = 16 << 10
	// signatureLen is an Ed25519 signature as unpadded base64url.
	signatureLen = 86
)

// desktopSignatureContext is the first line of the string a desktop signs.
const desktopSignatureContext = "elitea-assembler-v1"

// partKinds are the kinds a desktop may claim for a part (the gateway's
// closed set).
var partKinds = map[string]bool{"user_turn": true, "tool_result": true, "envelope": true}

// DesktopAttestation is what the edge forwards for a desktop request: its
// device and registered key from the key store, and the desktop's signature
// and part kinds as sent.
type DesktopAttestation struct {
	DeviceID  string
	PublicKey string
	Signature string
	PartKinds string
}

// DesktopKey is a registered assembler key: the device (the native session
// id) and the 32-byte Ed25519 public key.
type DesktopKey struct {
	DeviceID  string
	PublicKey ed25519.PublicKey
}

// DesktopKeyLookup reads the registered key of the live device anchored on
// tokenID. found is false for a device with no key, a revoked device or a
// token that anchors no device.
type DesktopKeyLookup func(ctx context.Context, tokenID string) (key DesktopKey, found bool, err error)

// DesktopKeys is a cached DesktopKeyLookup.
type DesktopKeys struct {
	lookup DesktopKeyLookup
	ttl    time.Duration
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]desktopKeyEntry
}

type desktopKeyEntry struct {
	key     DesktopKey
	expires time.Time
}

// NewDesktopKeys caches a found key for at most 60 seconds per token id. A
// failed lookup and a device with no key are not cached, so a key
// registered right after sign-in serves the next request. A revoked
// device's token no longer authenticates, so a request never reaches a key
// cached before the revocation. A replaced key is caught by the signature
// check of desktopAttestation, which reads the store again when the cached
// key does not verify.
func NewDesktopKeys(lookup DesktopKeyLookup) *DesktopKeys {
	return &DesktopKeys{lookup: lookup, ttl: desktopKeyTTL, now: time.Now, entries: map[string]desktopKeyEntry{}}
}

// Key answers the key of the device anchored on tokenID, from the cache when
// it holds one.
func (k *DesktopKeys) Key(ctx context.Context, tokenID string) (DesktopKey, bool, error) {
	now := k.now()
	k.mu.Lock()
	entry, ok := k.entries[tokenID]
	k.mu.Unlock()
	if ok && now.Before(entry.expires) {
		return entry.key, true, nil
	}
	return k.Fresh(ctx, tokenID)
}

// Fresh reads the key of the device anchored on tokenID from the store and
// caches it when found; a device with no key drops any cached entry.
func (k *DesktopKeys) Fresh(ctx context.Context, tokenID string) (DesktopKey, bool, error) {
	key, found, err := k.lookup(ctx, tokenID)
	if err != nil {
		return DesktopKey{}, false, err
	}
	now := k.now()
	k.mu.Lock()
	defer k.mu.Unlock()
	if !found {
		delete(k.entries, tokenID)
		return DesktopKey{}, false, nil
	}
	if len(k.entries) >= maxDesktopKeyEntries {
		for id, e := range k.entries {
			if !now.Before(e.expires) {
				delete(k.entries, id)
			}
		}
		if len(k.entries) >= maxDesktopKeyEntries {
			k.entries = map[string]desktopKeyEntry{}
		}
	}
	k.entries[tokenID] = desktopKeyEntry{key: key, expires: now.Add(k.ttl)}
	return key, true, nil
}

// errNoDesktopRun is desktopAttestation's reason for a signed desktop
// request with no verified run id: the signature binds the run, so such a
// request is never marked (a run id the verifier refused, or an edge of the
// operator's own in front that removes X-Elitea-Execution-Id; the chart's
// edges forward it since #3454, and Proxy.identity logs the absence once).
var errNoDesktopRun = errors.New("signed desktop request without a verified run id")

// desktopAttestation is the attestation of r on the public /llm route, or
// nil. id is the identity resolveIdentity already resolved; the request
// carries no other assembler. Only a chat completion is ever marked: it is
// the one route a desktop local turn calls, and the one the gateway checks.
//
// The edge checks the signature itself with the device's key before it
// marks the request, so a stale cached key (one the device replaced) is
// read again from the store, and a request that does not verify is never
// marked. To do so it reads the body (up to the gateway's ceiling) and puts
// the bytes back on r. The gateway checks it again: it trusts nothing this
// edge did not sign.
func desktopAttestation(ctx context.Context, keys *DesktopKeys, r *http.Request, rpc gatewayRPC, id identity) (*DesktopAttestation, error) {
	if keys == nil || rpc != rpcChatCompletions || id.assembler != "" || assemblerPeerFrom(ctx) != peerNone {
		return nil, nil
	}
	user, ok := principalToken(ctx)
	if !ok || !nativeCaller(ctx) {
		return nil, nil
	}
	signature, kinds := single(r.Header, HeaderAssemblerSignature), single(r.Header, HeaderPartKinds)
	if !validSignatureShape(signature) || !validPartKinds(kinds) {
		return nil, nil
	}
	if id.executionID == "" {
		return nil, errNoDesktopRun
	}
	original := r.Body
	body, err := readBody(original)
	if err != nil {
		// The gateway client meets the same error when it reads the body.
		r.Body = readCloser{io.MultiReader(bytes.NewReader(body), failingReader{err}), original}
		return nil, nil
	}
	r.Body = readCloser{bytes.NewReader(body), original}
	if len(body) >= maxGatewayRequestBody {
		// Past the gateway's ceiling: refused there, nothing to mark.
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, executionVerifyTimeout)
	defer cancel()
	signed := desktopSignedString(id.executionID, body, kinds)
	key, found, err := keys.Key(ctx, user)
	if err == nil && found && !desktopVerifies(key, signed, signature) {
		// The device may have replaced its key since it was cached.
		key, found, err = keys.Fresh(ctx, user)
	}
	if err != nil || !found || !desktopVerifies(key, signed, signature) {
		// Served as caller text, as before this edge read the headers.
		return nil, nil
	}
	return &DesktopAttestation{
		DeviceID:  key.DeviceID,
		PublicKey: base64.RawURLEncoding.EncodeToString(key.PublicKey),
		Signature: signature,
		PartKinds: kinds,
	}, nil
}

// readCloser reads the bytes desktopAttestation read and closes the
// request's own body.
type readCloser struct {
	io.Reader
	body io.Closer
}

func (r readCloser) Close() error {
	if r.body == nil {
		return nil
	}
	return r.body.Close()
}

// failingReader answers err, the error the first read of the body met.
type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

// desktopSignedString builds what a desktop signs, for the device
// desktopVerifies passes: the context, the device id, the run, the hex
// SHA-256 of the exact body and the part kinds.
func desktopSignedString(executionID string, body []byte, kinds string) func(device string) []byte {
	sum := sha256.Sum256(body)
	tail := "\n" + executionID + "\n" + hex.EncodeToString(sum[:]) + "\n" + kinds
	return func(device string) []byte {
		return []byte(desktopSignatureContext + "\n" + device + tail)
	}
}

// desktopVerifies reports a well-formed key whose signature over signed
// verifies.
func desktopVerifies(key DesktopKey, signed func(string) []byte, signature string) bool {
	if !validDeviceID(key.DeviceID) || len(key.PublicKey) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	return err == nil && ed25519.Verify(key.PublicKey, signed(key.DeviceID), sig)
}

// single is the one value of name in h, "" when it is absent or repeated.
func single(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

// nativeCaller reports a principal authenticated by a native device's
// access token (only the native validator sets NativeClientID).
func nativeCaller(ctx context.Context) bool {
	user, ok := auth.UserFromContext(ctx)
	return ok && user.NativeClientID != ""
}

// validSignatureShape reports an unpadded base64url Ed25519 signature.
func validSignatureShape(value string) bool {
	if len(value) != signatureLen {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(raw) == ed25519.SignatureSize && base64.RawURLEncoding.EncodeToString(raw) == value
}

// validPartKinds reports a comma-separated list of known part kinds.
func validPartKinds(value string) bool {
	if value == "" || len(value) > maxPartKindsLen {
		return false
	}
	for kind := range strings.SplitSeq(value, ",") {
		if !partKinds[kind] {
			return false
		}
	}
	return true
}

// validDeviceID reports a device id as the key store writes it: a UUID in
// lower case.
func validDeviceID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}
