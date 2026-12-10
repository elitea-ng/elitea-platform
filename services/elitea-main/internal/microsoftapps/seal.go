package microsoftapps

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// KeyLabel is the HKDF label of the registry's custody key, recorded on every
// row (ADR-0057 decision 4).
const KeyLabel = "elitea/microsoft-oauth-apps/v1"

// CurrentKeyVersion is the key version new ciphertext is sealed under. Key
// rotation follows ADR-0039 A1.2: a row records its version and a background job
// re-seals; until then the version is 1.
const CurrentKeyVersion = 1

// Secret is a client secret in memory. It redacts itself in every format, log
// and JSON encoding, so a struct that carries one cannot leak it through a
// handler that marshals the struct, a %v in an error, or a slog attribute. The
// only way to the plaintext is Reveal, and its callers are the code exchange and
// the refresh in this process.
type Secret struct{ value string }

// NewSecret wraps a plaintext.
func NewSecret(value string) Secret { return Secret{value: value} }

// Reveal returns the plaintext. Call it only to build the request to Entra's
// token endpoint.
func (s Secret) Reveal() string { return s.value }

// Empty reports no secret.
func (s Secret) Empty() bool { return s.value == "" }

const redacted = "[redacted]"

// String implements fmt.Stringer.
func (Secret) String() string { return redacted }

// GoString implements fmt.GoStringer (%#v).
func (Secret) GoString() string { return redacted }

// Format implements fmt.Formatter, so no verb prints the value.
func (Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// MarshalJSON implements json.Marshaler.
func (Secret) MarshalJSON() ([]byte, error) { return json.Marshal(redacted) }

// MarshalText implements encoding.TextMarshaler.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// secretAAD is the additional data of a sealed client secret. It binds the
// ciphertext to its row, its client and its key: copied to another app, kept after
// the client id changed, or opened under another key version, it does not open. The
// authority is not bound: an Entra secret belongs to the app registration, not to
// the tenant that signs in, so moving an app between tenants keeps a valid secret.
type secretAAD struct {
	AppID      string
	ClientID   string
	KeyVersion int
}

func (a secretAAD) bytes() []byte {
	encoded, _ := json.Marshal([]any{
		"microsoft_oauth_app", KeyLabel, "client_secret", a.AppID, a.ClientID, a.KeyVersion,
	})
	return encoded
}

// sealer is the custody cipher: AES-256-GCM, random nonce, under a key derived by
// HKDF-SHA256 from the vault master key ring's active key, in an envelope that
// names the key id (internal/vaultseal, issue 2957).
type sealer struct {
	aead *vaultseal.Sealer
	// macKeys are the seed digest keys of every key id of the ring, so a
	// digest stored under an older key id is still recognised (seedMatches).
	macKeys map[string][]byte
}

func newSealer(ring *vaultkey.Ring) (*sealer, error) {
	if ring == nil {
		return nil, errors.New("microsoftapps: the vault master key ring is required")
	}
	aead, err := vaultseal.New(ring, KeyLabel)
	if err != nil {
		return nil, fmt.Errorf("microsoftapps: derive the custody key: %w", err)
	}
	macKeys, err := vaultseal.DeriveKeys(ring, SeedDigestLabel)
	if err != nil {
		return nil, fmt.Errorf("microsoftapps: derive the digest key: %w", err)
	}
	return &sealer{aead: aead, macKeys: macKeys}, nil
}

// SeedDigestLabel is the HKDF label of the key that digests a Helm seed entry.
const SeedDigestLabel = "elitea/microsoft-oauth-apps/seed-digest/v1"

// digest is a keyed digest of data under the active key id: the same input
// gives the same digest, and the digest reveals nothing about a secret in it
// to anyone without the master key.
func (s *sealer) digest(data []byte) string {
	return digestUnder(s.macKeys[s.aead.ActiveKeyID()], data)
}

// seedMatches reports whether stored is data's digest under any key id of the
// ring, and whether that key id is the active one. A digest made under an
// older key id still means "unchanged"; the seed then re-stamps it under the
// active key id, so no row keeps a digest only an older key can recognise.
func (s *sealer) seedMatches(data []byte, stored string) (matches, active bool) {
	if stored == "" {
		return false, false
	}
	activeID := s.aead.ActiveKeyID()
	if hmac.Equal([]byte(digestUnder(s.macKeys[activeID], data)), []byte(stored)) {
		return true, true
	}
	for kid, key := range s.macKeys {
		if kid != activeID && hmac.Equal([]byte(digestUnder(key, data)), []byte(stored)) {
			return true, false
		}
	}
	return false, false
}

func digestUnder(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// AppsTable is the app registry's sealed client secrets for the vault key
// rotation.
func AppsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "microsoft_oauth_apps", Label: KeyLabel, Relation: "elitea_identity.microsoft_oauth_apps",
		Key: "id", KeyType: vaultseal.KeyUUID,
		Columns: []string{"client_secret_ciphertext"},
		Fields:  []string{"id::text", "client_id", "coalesce(key_version, 0)"},
		AAD: func(_ string, f []any) ([]byte, error) {
			id, err1 := vaultseal.String(f, 0)
			client, err2 := vaultseal.String(f, 1)
			version, err3 := vaultseal.Int64(f, 2)
			if err := errors.Join(err1, err2, err3); err != nil {
				return nil, err
			}
			return secretAAD{AppID: id, ClientID: client, KeyVersion: int(version)}.bytes(), nil
		},
	}
}

func (s *sealer) seal(secret string, aad secretAAD) []byte {
	plaintext := []byte(secret)
	defer clear(plaintext)
	return s.aead.Seal(plaintext, aad.bytes())
}

func (s *sealer) open(ciphertext []byte, aad secretAAD) (Secret, error) {
	plaintext, err := s.aead.Open(ciphertext, aad.bytes())
	if err != nil {
		return Secret{}, vaultseal.Refusal(ErrCustodyIntegrity, err)
	}
	defer clear(plaintext)
	return NewSecret(string(plaintext)), nil
}
