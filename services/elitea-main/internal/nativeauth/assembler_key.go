package nativeauth

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
)

// The desktop assembler key (ADR-0058 §3, story E9.10a): one Ed25519 public
// key per registered desktop device, in elitea_auth.native_device_assembler_keys
// (shared 0333). The desktop holds the private key in its keystore and signs
// its local-turn model requests with it; the gateway verifies the signature
// against this key (E9.11). The server never holds a private key.
//
// A key is registered with the device credential after native sign-in, never
// through the token endpoint or the authorize flow, and only for the device
// whose access token makes the call. Revoking the device deletes the key in
// the revocation's transaction (revokeFamily), and deleting the session row
// cascades to it.

// AssemblerKeyProofContext is the first line of the message a registration's
// proof signs: "elitea-assembler-key-v1\n<device_id>\n<public_key>", where
// <device_id> is the device's id in lower case and <public_key> the key as
// unpadded base64url.
const AssemblerKeyProofContext = "elitea-assembler-key-v1"

// AssemblerKey is a device's registered key.
type AssemblerKey struct {
	SessionID    string
	PublicKey    ed25519.PublicKey
	KeyID        string
	RegisteredAt time.Time
}

// AssemblerKeyInfo is what the device's owner may read back: never the key.
type AssemblerKeyInfo struct {
	KeyID        string    `json:"key_id"`
	RegisteredAt time.Time `json:"registered_at"`
}

// The refusals of the assembler key store.
var (
	// ErrAssemblerKeyDesktopOnly: the device is not a desktop (macos,
	// windows, linux).
	ErrAssemblerKeyDesktopOnly = errors.New("nativeauth: assembler keys are for desktop devices only")
	// ErrAssemblerKeyNotRegistered: the caller's device has no key.
	ErrAssemblerKeyNotRegistered = errors.New("nativeauth: no assembler key is registered for the device")
	// ErrAssemblerKeyInvalid: the key is not 32 bytes of base64url, or the
	// proof is not a valid Ed25519 signature by that key over the message.
	ErrAssemblerKeyInvalid = errors.New("nativeauth: the assembler key or its proof is invalid")
)

// desktopPlatforms are the platforms that may hold an assembler key.
var desktopPlatforms = map[string]bool{"macos": true, "windows": true, "linux": true}

// AssemblerKeyID is the key's id: the hex of the first 8 bytes of the
// SHA-256 of the key.
func AssemblerKeyID(publicKey []byte) string {
	sum := sha256.Sum256(publicKey)
	return hex.EncodeToString(sum[:8])
}

// AssemblerKeyProofMessage is the message a registration's proof signs.
func AssemblerKeyProofMessage(deviceID string, publicKey []byte) []byte {
	return []byte(AssemblerKeyProofContext + "\n" + strings.ToLower(deviceID) + "\n" +
		base64.RawURLEncoding.EncodeToString(publicKey))
}

// decodeBase64URL accepts canonical base64url only, with or without padding:
// a value is accepted only when it is exactly the encoding of what it decodes
// to, so one key or proof has one spelling (no line breaks, no non-zero
// trailing bits).
func decodeBase64URL(value string) ([]byte, error) {
	encoding := base64.RawURLEncoding
	if strings.HasSuffix(value, "=") {
		encoding = base64.URLEncoding
	}
	decoded, err := encoding.DecodeString(value)
	if err != nil || encoding.EncodeToString(decoded) != value {
		return nil, ErrAssemblerKeyInvalid
	}
	return decoded, nil
}

// ParseAssemblerKeyRegistration checks a registration's key and proof (both
// base64url) for deviceID and answers the key, or ErrAssemblerKeyInvalid. The
// proof shows that the caller holds the private half of the key it
// registers; it does not show which binary holds it.
func ParseAssemblerKeyRegistration(deviceID, publicKey, proof string) (ed25519.PublicKey, error) {
	key, err := decodeBase64URL(publicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, ErrAssemblerKeyInvalid
	}
	signature, err := decodeBase64URL(proof)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return nil, ErrAssemblerKeyInvalid
	}
	if !ed25519.Verify(key, AssemblerKeyProofMessage(deviceID, key), signature) {
		return nil, ErrAssemblerKeyInvalid
	}
	return ed25519.PublicKey(key), nil
}

// callerDevice locks the caller's own live device: the session deviceID of
// userID whose anchor is the token that authenticated the call. Any other
// device, a revoked one included, is ErrDeviceNotFound; a device that is not
// a desktop is ErrAssemblerKeyDesktopOnly.
func callerDevice(ctx context.Context, q pgx.Tx, userID objectids.UserID, tokenID, deviceID string, lock bool) error {
	token, tokenOK := objectids.Param[objectids.TokenID](tokenID)
	if !validUUID(deviceID) || !tokenOK || !userID.Valid() {
		return ErrDeviceNotFound
	}
	query := `
		SELECT platform FROM elitea_auth.native_sessions
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL AND token_id IS NOT NULL
		  AND token_id = $3`
	if lock {
		query += ` FOR UPDATE`
	}
	var platform string
	err := q.QueryRow(ctx, query, deviceID, userID, token).Scan(&platform)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return unavailable("read device", err)
	}
	if !desktopPlatforms[platform] {
		return ErrAssemblerKeyDesktopOnly
	}
	return nil
}

// RegisterAssemblerKey registers key for the caller's own desktop device, or
// replaces the key it has (the replacement takes effect at once; there is no
// history). It answers the stored key's info and whether a key was replaced.
func (s *Store) RegisterAssemblerKey(ctx context.Context, userID objectids.UserID, tokenID, deviceID string,
	key ed25519.PublicKey) (AssemblerKeyInfo, bool, error) {
	if len(key) != ed25519.PublicKeySize {
		return AssemblerKeyInfo{}, false, ErrAssemblerKeyInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return AssemblerKeyInfo{}, false, unavailable("begin assembler key", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := callerDevice(ctx, tx, userID, tokenID, deviceID, true); err != nil {
		return AssemblerKeyInfo{}, false, err
	}
	var replaced bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM elitea_auth.native_device_assembler_keys WHERE session_id = $1)`,
		deviceID).Scan(&replaced); err != nil {
		return AssemblerKeyInfo{}, false, unavailable("read assembler key", err)
	}
	info := AssemblerKeyInfo{KeyID: AssemblerKeyID(key)}
	if err := tx.QueryRow(ctx, `
		INSERT INTO elitea_auth.native_device_assembler_keys (session_id, public_key, key_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (session_id) DO UPDATE
		SET public_key = EXCLUDED.public_key, key_id = EXCLUDED.key_id, registered_at = now()
		RETURNING registered_at`, deviceID, []byte(key), info.KeyID).Scan(&info.RegisteredAt); err != nil {
		return AssemblerKeyInfo{}, false, unavailable("store assembler key", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return AssemblerKeyInfo{}, false, unavailable("commit assembler key", err)
	}
	return info, replaced, nil
}

// AssemblerKeyOf answers the key id and registration time of the caller's
// own desktop device: ErrDeviceNotFound for any other device,
// ErrAssemblerKeyDesktopOnly for a mobile one, ErrAssemblerKeyNotRegistered
// when it has none.
func (s *Store) AssemblerKeyOf(ctx context.Context, userID objectids.UserID, tokenID, deviceID string) (AssemblerKeyInfo, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return AssemblerKeyInfo{}, unavailable("begin assembler key read", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := callerDevice(ctx, tx, userID, tokenID, deviceID, false); err != nil {
		return AssemblerKeyInfo{}, err
	}
	var info AssemblerKeyInfo
	err = tx.QueryRow(ctx, `
		SELECT key_id, registered_at FROM elitea_auth.native_device_assembler_keys WHERE session_id = $1`,
		deviceID).Scan(&info.KeyID, &info.RegisteredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AssemblerKeyInfo{}, ErrAssemblerKeyNotRegistered
	}
	if err != nil {
		return AssemblerKeyInfo{}, unavailable("read assembler key", err)
	}
	return info, nil
}

// AssemblerKeyByAnchor answers the key of the live device session anchored
// on the token row tokenID: the key a verifier reads for a request made with
// that device's access token. A revoked session, or one without a key, is
// ErrAssemblerKeyNotRegistered.
func (s *Store) AssemblerKeyByAnchor(ctx context.Context, tokenID string) (AssemblerKey, error) {
	token, ok := objectids.Param[objectids.TokenID](tokenID)
	if !ok {
		return AssemblerKey{}, ErrAssemblerKeyNotRegistered
	}
	var key AssemblerKey
	var raw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT k.session_id::text, k.public_key, k.key_id, k.registered_at
		FROM elitea_auth.native_device_assembler_keys AS k
		JOIN elitea_auth.native_sessions AS s ON s.id = k.session_id
		WHERE s.revoked_at IS NULL AND s.token_id IS NOT NULL AND s.token_id = $1`,
		token).Scan(&key.SessionID, &raw, &key.KeyID, &key.RegisteredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AssemblerKey{}, ErrAssemblerKeyNotRegistered
	}
	if err != nil {
		return AssemblerKey{}, unavailable("read assembler key", err)
	}
	key.PublicKey = ed25519.PublicKey(raw)
	return key, nil
}

// DeleteAssemblerKey deletes a device's key, if it has one.
func (s *Store) DeleteAssemblerKey(ctx context.Context, deviceID string) error {
	if !validUUID(deviceID) {
		return nil
	}
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM elitea_auth.native_device_assembler_keys WHERE session_id = $1`, deviceID); err != nil {
		return unavailable("delete assembler key", err)
	}
	return nil
}

// deleteAssemblerKeyTx is revokeFamily's step: a revoked device keeps no key.
func deleteAssemblerKeyTx(ctx context.Context, tx pgx.Tx, sessionID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM elitea_auth.native_device_assembler_keys WHERE session_id = $1`, sessionID)
	return err
}
