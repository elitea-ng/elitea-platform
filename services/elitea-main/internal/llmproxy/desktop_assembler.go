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
//     desktopKeyTTL per token id;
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
// Only a native desktop caller (auth.User.NativeClientID and TokenID) that
// sent both headers, whose execution id verified, and whose device has a
// registered key gets the mark. Every other request has none of the four
// values: a personal access token, a browser session, a worker or engine
// call (which carry their own assembler) and a desktop without a key.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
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
	found   bool
	expires time.Time
}

// NewDesktopKeys caches lookup for at most 60 seconds per token id. A
// failed lookup is not cached. A revoked device's token no longer
// authenticates, so a request never reaches a key cached before the
// revocation.
func NewDesktopKeys(lookup DesktopKeyLookup) *DesktopKeys {
	return &DesktopKeys{lookup: lookup, ttl: desktopKeyTTL, now: time.Now, entries: map[string]desktopKeyEntry{}}
}

// Key answers the key of the device anchored on tokenID.
func (k *DesktopKeys) Key(ctx context.Context, tokenID string) (DesktopKey, bool, error) {
	now := k.now()
	k.mu.Lock()
	entry, ok := k.entries[tokenID]
	k.mu.Unlock()
	if ok && now.Before(entry.expires) {
		return entry.key, entry.found, nil
	}
	key, found, err := k.lookup(ctx, tokenID)
	if err != nil {
		return DesktopKey{}, false, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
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
	k.entries[tokenID] = desktopKeyEntry{key: key, found: found, expires: now.Add(k.ttl)}
	return key, found, nil
}

// desktopAttestation is the attestation of a request on the public /llm
// route, or nil. id is the identity resolveIdentity already resolved; the
// request carries no other assembler.
func desktopAttestation(ctx context.Context, keys *DesktopKeys, inbound http.Header, id identity) *DesktopAttestation {
	if keys == nil || id.assembler != "" || id.executionID == "" || assemblerPeerFrom(ctx) != peerNone {
		return nil
	}
	user, ok := principalToken(ctx)
	if !ok || !nativeCaller(ctx) {
		return nil
	}
	signature, kinds := single(inbound, HeaderAssemblerSignature), single(inbound, HeaderPartKinds)
	if !validSignatureShape(signature) || !validPartKinds(kinds) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, executionVerifyTimeout)
	defer cancel()
	key, found, err := keys.Key(ctx, user)
	if err != nil || !found || !validDeviceID(key.DeviceID) || len(key.PublicKey) != ed25519.PublicKeySize {
		// Served as caller text, as before this edge read the headers.
		return nil
	}
	return &DesktopAttestation{
		DeviceID:  key.DeviceID,
		PublicKey: base64.RawURLEncoding.EncodeToString(key.PublicKey),
		Signature: signature,
		PartKinds: kinds,
	}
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
