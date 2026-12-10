package account

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"
)

// FernetVault resolves project secret references from the Fernet-encrypted vault
// (centry.secrets_key / centry.secrets_data). It is decrypt-only: the gateway
// never writes to the vault (elitea-main's secrets handler owns writes).
//
// Encryption scheme (Python cryptography.fernet.Fernet — must byte-match the
// legacy secrets plugin and elitea-main's internal/api/v2/secrets handler):
//
//	32-byte key   = <first-16 bytes: HMAC-SHA256 signing key>
//	                <last-16 bytes:  AES-128-CBC encryption key>
//	Token layout  = base64url( version[1] | timestamp[8] | iv[16] |
//	                            ciphertext[N] | hmac[32] )
//
// The project-level Fernet key is stored in centry.secrets_key as the 44-byte
// URL-safe base64 encoding of its 32 bytes (`Fernet.generate_key()` output),
// itself Fernet-encrypted with a master key when one is configured
// (SECRETS_MASTER_KEY env var, base64url-encoded 32-byte Fernet key).
type FernetVault struct {
	db        rowQuerier
	masterKey []byte // nil when SECRETS_MASTER_KEY is unset (keys stored unwrapped)
	// rejectLiterals refuses a credential value that is not a
	// {{secret.NAME}} reference (LiteralCredentialsEnvVar=reject, #2964).
	rejectLiterals bool
}

// LiteralCredentialsEnvVar selects what the vault does with a stored
// credential value that is not a {{secret.NAME}} reference: "accept" (the
// default) uses the value as it is; "reject" refuses it with
// ErrLiteralCredential, so only credentials kept in the project vault reach a
// provider. Any other value stops start-up.
const LiteralCredentialsEnvVar = "ELITEA_GATEWAY_LITERAL_CREDENTIALS"

// The two values LiteralCredentialsEnvVar accepts.
const (
	LiteralCredentialsAccept = "accept"
	LiteralCredentialsReject = "reject"
)

// LiteralCredentialReason is the rejection reason for a stored credential
// that holds its value in plain text while LiteralCredentialsEnvVar=reject.
const LiteralCredentialReason = "LITERAL_PROVIDER_CREDENTIAL"

// ErrLiteralCredential is the refusal of a plaintext credential value. It
// never carries the value.
var ErrLiteralCredential = errors.New(LiteralCredentialReason)

// RejectLiteralCredentialsFromEnv reads LiteralCredentialsEnvVar. It reports
// true for "reject", false for "accept" or an unset variable, and an error
// that names the variable (never echoing the value) for anything else.
func RejectLiteralCredentialsFromEnv(getenv func(string) string) (bool, error) {
	switch strings.TrimSpace(getenv(LiteralCredentialsEnvVar)) {
	case "", LiteralCredentialsAccept:
		return false, nil
	case LiteralCredentialsReject:
		return true, nil
	default:
		return false, fmt.Errorf("%s must be %q or %q", LiteralCredentialsEnvVar,
			LiteralCredentialsAccept, LiteralCredentialsReject)
	}
}

var _ vaultDecryptor = (*FernetVault)(nil)

// vaultData is the JSON stored (after Fernet encryption) in centry.secrets_data.
type vaultData struct {
	Secrets       map[string]json.RawMessage `json:"secrets"`
	HiddenSecrets map[string]json.RawMessage `json:"hidden_secrets"`
}

// MasterKeyEnvVar names the vault master key. elitea-main reads the same
// variable (internal/api/v2/secrets.MasterKeyEnvVar), and the two services must
// carry the same value: they open the same centry.secrets_key rows.
const MasterKeyEnvVar = "SECRETS_MASTER_KEY"

// AllowUnwrappedEnvVar is the development-only opt-out that lets the gateway
// start with no master key and read project keys stored unwrapped. It is the
// variable elitea-main honours for the same purpose
// (internal/api/v2/secrets.AllowUnwrappedEnvVar), so one setting covers a local
// stack. Without it an absent master key stops the gateway at start-up
// (cmd/elitea-llm-gateway/master_key_gate.go).
const AllowUnwrappedEnvVar = "ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS"

// MasterKeyFromEnv reads the master key and validates it. It returns nil, nil
// when the variable is unset and an error when it is set and malformed. The
// error names the variable and the decode fault, never the value.
//
// getenv is injected so a test can supply a value without t.Setenv, which
// forbids t.Parallel.
func MasterKeyFromEnv(getenv func(string) string) ([]byte, error) {
	value := getenv(MasterKeyEnvVar)
	if value == "" {
		return nil, nil
	}
	// A key that was published in the source repository is known to
	// everyone and wraps nothing (#2958). The check compares digests only,
	// and the error does not repeat the value.
	if secretstrength.Burned(value) {
		return nil, fmt.Errorf("%s holds a key that was published in the source repository and must be treated as known; "+
			"generate a new key and re-wrap the stored project keys under it with "+
			"deploy/scripts/rewrap-centry-vault.py --from-key-file --to-key-file "+
			"(docs: /deployment/vault-key-rotation-runbook) before you start", MasterKeyEnvVar)
	}
	raw, err := fernetDecodeKey(value)
	if err != nil {
		return nil, fmt.Errorf("%s is set and malformed: %w; supply a base64url-encoded 32-byte Fernet key "+
			"with no stray spaces or tabs", MasterKeyEnvVar, err)
	}
	return raw, nil
}

// NewFernetVault constructs a FernetVault with the master key from
// SECRETS_MASTER_KEY (see MasterKeyFromEnv). Without the key the vault treats
// project keys as stored unwrapped, matching centry and the elitea-main secrets
// handler; cmd/elitea-llm-gateway refuses that state at start-up unless the
// development opt-out is set. A set but malformed key is an error — degrading
// to single-level storage would fail every wrapped-key decrypt at runtime with
// no actionable signal.
func NewFernetVault(db rowQuerier) (*FernetVault, error) {
	masterKey, err := MasterKeyFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	rejectLiterals, err := RejectLiteralCredentialsFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	return &FernetVault{db: db, masterKey: masterKey, rejectLiterals: rejectLiterals}, nil
}

// Resolve returns the plaintext for secretRef within projectID. When secretRef is
// not a {{secret.NAME}} reference it is a literal credential: it is returned
// verbatim, or refused with ErrLiteralCredential when the vault rejects
// literals. An empty value is not a credential and is returned as it is in
// both modes, so an unset optional field keeps its meaning.
func (v *FernetVault) Resolve(ctx context.Context, projectID, secretRef string) (string, error) {
	name, isRef := parseSecretRef(secretRef)
	if !isRef {
		if v.rejectLiterals && secretRef != "" {
			return "", ErrLiteralCredential
		}
		return secretRef, nil
	}
	vault, err := v.readVault(ctx, projectID)
	if err != nil {
		return "", err
	}
	if value, ok := vault.Secrets[name]; ok {
		return decodeVaultSecret(value, name)
	}
	if value, ok := vault.HiddenSecrets[name]; ok {
		return decodeVaultSecret(value, name)
	}
	return "", fmt.Errorf("secret %q not found in project %s vault", name, projectID)
}

// decodeVaultSecret requires the referenced value to be a string without
// requiring every unrelated entry in a legacy Python-written vault to have
// that type. The Python engine stores arbitrary JSON values in the same maps,
// so decoding the whole map as map[string]string makes one numeric setting
// prevent an otherwise valid API-key reference from resolving.
func decodeVaultSecret(value json.RawMessage, name string) (string, error) {
	var secret string
	if err := json.Unmarshal(value, &secret); err != nil {
		return "", fmt.Errorf("secret %q is not a string", name)
	}
	return secret, nil
}

// parseSecretRef reports whether ref is a {{secret.NAME}} reference and returns
// the secret name when it is. A bare value is treated as a literal.
func parseSecretRef(ref string) (name string, isRef bool) {
	const prefix = "{{secret."
	const suffix = "}}"
	if strings.HasPrefix(ref, prefix) && strings.HasSuffix(ref, suffix) {
		return strings.TrimSuffix(strings.TrimPrefix(ref, prefix), suffix), true
	}
	return "", false
}

// readVault decrypts and returns the vault for a project. The project Fernet key
// is unwrapped with the master key (when set) before decrypting the vault blob.
func (v *FernetVault) readVault(ctx context.Context, projectID string) (vaultData, error) {
	key := fmt.Sprintf("project-%s", projectID)

	var keyBytes, dataBytes []byte
	if err := v.db.QueryRow(ctx,
		`SELECT data FROM centry.secrets_key WHERE id = $1`, key,
	).Scan(&keyBytes); err != nil {
		return vaultData{}, fmt.Errorf("secrets_key not found for project %s: %w", projectID, err)
	}
	if err := v.db.QueryRow(ctx,
		`SELECT data FROM centry.secrets_data WHERE id = $1`, key,
	).Scan(&dataBytes); err != nil {
		return vaultData{}, fmt.Errorf("secrets_data not found for project %s: %w", projectID, err)
	}

	fernetKey, err := v.decryptKey(keyBytes)
	if err != nil {
		return vaultData{}, fmt.Errorf("decrypt project key: %w", err)
	}
	plaintext, err := fernetDecrypt(fernetKey, dataBytes)
	if err != nil {
		return vaultData{}, fmt.Errorf("decrypt vault data: %w", err)
	}

	var vd vaultData
	if err := json.Unmarshal(plaintext, &vd); err != nil {
		return vaultData{}, fmt.Errorf("unmarshal vault data: %w", err)
	}
	if vd.Secrets == nil {
		vd.Secrets = map[string]json.RawMessage{}
	}
	if vd.HiddenSecrets == nil {
		vd.HiddenSecrets = map[string]json.RawMessage{}
	}
	return vd, nil
}

// decryptKey unwraps the stored key bytes back to a 32-byte Fernet key.
//
// It accepts BOTH stored representations. The one centry actually writes is the
// 44-byte URL-safe base64 ENCODING of the 32 key bytes — that is what
// `cryptography.fernet.Fernet.generate_key()` returns and what the legacy secrets
// plugin's `_write_key` persists verbatim (or master-key-wrapped). The raw 32
// bytes are the legacy form earlier builds of elitea-main's secrets handler
// wrote; those rows must keep opening, or an upgrade locks projects out of their
// own secrets. This mirrors the reconciliation in
// services/elitea-main/internal/api/v2/secrets (handler.decryptKey).
//
// With a master key set, the wrapping is applied over whichever representation
// is stored, so unwrap first and then decide.
func (v *FernetVault) decryptKey(stored []byte) ([]byte, error) {
	if v.masterKey != nil {
		unwrapped, err := fernetDecrypt(v.masterKey, stored)
		if err != nil {
			return nil, err
		}
		stored = unwrapped
	}
	if len(stored) == 32 {
		return stored, nil
	}
	key, err := fernetDecodeKey(string(stored))
	if err != nil {
		return nil, fmt.Errorf("stored key is neither the 44-byte base64 form nor raw 32 bytes (%d bytes): %w", len(stored), err)
	}
	return key, nil
}

// ─── Fernet decryption (decrypt-only; mirrors the secrets handler) ─────────────

// fernetDecodeKey base64url-decodes a Fernet key string into 32 bytes.
func fernetDecodeKey(key string) ([]byte, error) {
	b, err := base64.URLEncoding.DecodeString(key)
	if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("fernet key must be 32 bytes, got %d", len(b))
	}
	return b, nil
}

// fernetDecrypt decrypts a Fernet token (base64url bytes) with a raw 32-byte key.
func fernetDecrypt(key, token []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("fernet key must be 32 bytes, got %d", len(key))
	}
	signingKey := key[:16]
	encKey := key[16:]

	raw, err := base64.URLEncoding.DecodeString(string(token))
	if err != nil {
		return nil, fmt.Errorf("base64 decode: %w", err)
	}
	// Minimum: 1 (ver) + 8 (ts) + 16 (iv) + 16 (≥1 block) + 32 (hmac) = 73
	if len(raw) < 73 {
		return nil, fmt.Errorf("token too short (%d bytes)", len(raw))
	}
	if raw[0] != 0x80 {
		return nil, fmt.Errorf("unsupported fernet version 0x%02x", raw[0])
	}

	mac := hmac.New(sha256.New, signingKey)
	mac.Write(raw[:len(raw)-32])
	if !hmac.Equal(mac.Sum(nil), raw[len(raw)-32:]) {
		return nil, fmt.Errorf("fernet HMAC mismatch")
	}

	iv := raw[9:25]
	ciphertext := raw[25 : len(raw)-32]
	if len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("ciphertext length not a multiple of block size")
	}

	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	plaintext := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)

	return pkcs7Unpad(plaintext)
}

// pkcs7Unpad removes PKCS#7 padding.
func pkcs7Unpad(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("empty data")
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > aes.BlockSize || pad > len(data) {
		return nil, fmt.Errorf("invalid PKCS#7 padding byte %d", pad)
	}
	for i := len(data) - pad; i < len(data); i++ {
		if data[i] != byte(pad) {
			return nil, fmt.Errorf("invalid PKCS#7 padding")
		}
	}
	return data[:len(data)-pad], nil
}
