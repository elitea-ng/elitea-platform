// Package signalkeys loads the LLM gateway's two security signal keys from
// mounted files (ADR-0058 decision 7 "Key custody" and "Key bootstrap",
// story E0.14d, issue #2640):
//
//   - the content digest key (KindGatewayContentDigest): an HMAC key, the
//     same on every replica, for the keyed digest of scanned content (digest
//     folding and the scan cache);
//   - the gateway signing key (KindGatewaySigning): the Ed25519 private key
//     that signs the signals the gateway publishes; Main holds the public
//     keys. Two keys may be listed during a rotation; the newest signs.
//
// The file formats are elitea-main's (services/elitea-main/internal/
// securitysignal/keys). The gateway is a separate module and cannot import
// Main, so the format code is duplicated here and both suites read one case
// file, services/elitea-main/internal/securitysignal/keys/testdata/
// key-formats.json, which is the conformance test.
//
// A missing key never stops the gateway, which is the reverse of its vault
// master key: Load never fails, a key whose variable is unset or whose file
// is absent is "missing", a file that does not parse is "invalid" and
// behaves as missing, and the feature that needs the key is off. A log line
// records each change of a key's state, and the gauge
// gateway_signal_key_state reports it. Files are read again every
// ReloadInterval; a later failed read keeps the last good keys.
//
// Key bytes never appear in a log line, an error or a metric.
package signalkeys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Kind names a key in logs and in the gauge's key label. The values are
// elitea-main's key kinds.
type Kind string

const (
	KindGatewayContentDigest Kind = "gateway_content_digest"
	KindGatewaySigning       Kind = "gateway_signing"
)

// The environment variables that name the gateway's key files, each a file a
// Secret is mounted at (the chart sets them in E0.14c, #2639).
const (
	// ContentDigestKeyFileEnv names the content digest key file
	// (FormatSymmetric).
	ContentDigestKeyFileEnv = "ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE"
	// SigningKeyFileEnv names the gateway signing key file
	// (FormatEd25519Private).
	SigningKeyFileEnv = "ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE"
)

// Format is the on-disk format of a key file.
type Format string

const (
	// FormatSymmetric: {"keys":[{"id","secret","created"}]}; the secret is
	// used as the bytes of the string, 32 to 1024 bytes.
	FormatSymmetric Format = "symmetric"
	// FormatEd25519Private: as symmetric with private_key, one PEM "PRIVATE
	// KEY" block (PKCS#8) of an Ed25519 key.
	FormatEd25519Private Format = "ed25519_private"
	// FormatEd25519Public: as symmetric with public_key, one PEM "PUBLIC KEY"
	// block (PKIX). The gateway holds no public key file; the parser is here
	// so the whole shared case file is proved against this copy.
	FormatEd25519Public Format = "ed25519_public"
)

const (
	// MaxKeys: the current key and the one being retired or introduced.
	MaxKeys = 2
	// MinSecretBytes is the shortest accepted secret.
	MinSecretBytes = 32
	maxSecretBytes = 1024
	maxFileBytes   = 64 << 10
	// ReloadInterval is how often a key file is read again.
	ReloadInterval = 30 * time.Second
	// reservedKeyID is Main's unkeyed marker; no key may carry it.
	reservedKeyID = "nokey"
)

var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// SymmetricKey is one HMAC key.
type SymmetricKey struct {
	ID      string
	Secret  []byte
	Created time.Time
}

// PrivateKey is one Ed25519 signing key.
type PrivateKey struct {
	ID      string
	Key     ed25519.PrivateKey
	Created time.Time
}

// PublicKey is one Ed25519 verification key.
type PublicKey struct {
	ID      string
	Key     ed25519.PublicKey
	Created time.Time
}

// ErrInvalidKeyFile marks every refusal of a key file's content. Its
// messages name a field and a key id, never key material.
var ErrInvalidKeyFile = errors.New("security signal key file is invalid")

type fileKey struct {
	ID         string  `json:"id"`
	Created    string  `json:"created"`
	Secret     *string `json:"secret,omitempty"`
	PrivateKey *string `json:"private_key,omitempty"`
	PublicKey  *string `json:"public_key,omitempty"`
}

type fileDoc struct {
	Keys []fileKey `json:"keys"`
}

type rawKey struct {
	id       string
	created  time.Time
	material string
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidKeyFile}, args...)...)
}

func parseDoc(raw []byte, format Format) ([]rawKey, error) {
	if len(raw) > maxFileBytes {
		return nil, invalid("the file is larger than %d bytes", maxFileBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc fileDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, invalid("the file is not the expected JSON document")
	}
	if dec.More() {
		return nil, invalid("the file holds more than one JSON document")
	}
	if len(doc.Keys) == 0 || len(doc.Keys) > MaxKeys {
		return nil, invalid("the file must list 1 to %d keys", MaxKeys)
	}
	seen := map[string]bool{}
	out := make([]rawKey, 0, len(doc.Keys))
	for n, k := range doc.Keys {
		if !keyIDPattern.MatchString(k.ID) {
			return nil, invalid("key %d: id must match %s", n, keyIDPattern)
		}
		if k.ID == reservedKeyID {
			return nil, invalid("key %d: the id %q is reserved", n, reservedKeyID)
		}
		if seen[k.ID] {
			return nil, invalid("key %d: duplicate id", n)
		}
		seen[k.ID] = true
		created, err := time.Parse(time.RFC3339, k.Created)
		if err != nil {
			return nil, invalid("key %q: created must be an RFC 3339 time", k.ID)
		}
		material, err := materialOf(k, format)
		if err != nil {
			return nil, err
		}
		out = append(out, rawKey{id: k.ID, created: created, material: material})
	}
	if len(out) == 2 && out[0].created.Equal(out[1].created) {
		return nil, invalid("two keys have the same created time, so the newest is ambiguous")
	}
	return out, nil
}

func materialOf(k fileKey, format Format) (string, error) {
	fields := []struct {
		format Format
		name   string
		value  *string
	}{
		{FormatSymmetric, "secret", k.Secret},
		{FormatEd25519Private, "private_key", k.PrivateKey},
		{FormatEd25519Public, "public_key", k.PublicKey},
	}
	var material *string
	for _, f := range fields {
		switch {
		case f.format == format && f.value == nil:
			return "", invalid("key %q: the field %s is missing", k.ID, f.name)
		case f.format == format:
			material = f.value
		case f.value != nil:
			return "", invalid("key %q: the field %s does not belong in a %s key file", k.ID, f.name, format)
		}
	}
	return *material, nil
}

// ParseSymmetric parses a FormatSymmetric file.
func ParseSymmetric(raw []byte) ([]SymmetricKey, error) {
	keys, err := parseDoc(raw, FormatSymmetric)
	if err != nil {
		return nil, err
	}
	out := make([]SymmetricKey, 0, len(keys))
	for _, k := range keys {
		if len(k.material) < MinSecretBytes {
			return nil, invalid("key %q: secret must be at least %d bytes", k.id, MinSecretBytes)
		}
		if len(k.material) > maxSecretBytes {
			return nil, invalid("key %q: secret must be at most %d bytes", k.id, maxSecretBytes)
		}
		out = append(out, SymmetricKey{ID: k.id, Secret: []byte(k.material), Created: k.created})
	}
	return out, nil
}

// ParsePrivate parses a FormatEd25519Private file.
func ParsePrivate(raw []byte) ([]PrivateKey, error) {
	keys, err := parseDoc(raw, FormatEd25519Private)
	if err != nil {
		return nil, err
	}
	out := make([]PrivateKey, 0, len(keys))
	for _, k := range keys {
		der, err := onePEMBlock(k, "PRIVATE KEY")
		if err != nil {
			return nil, err
		}
		parsed, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, invalid("key %q: private_key is not a PKCS#8 key", k.id)
		}
		priv, ok := parsed.(ed25519.PrivateKey)
		if !ok {
			return nil, invalid("key %q: private_key is not an Ed25519 key", k.id)
		}
		out = append(out, PrivateKey{ID: k.id, Key: priv, Created: k.created})
	}
	return out, nil
}

// ParsePublic parses a FormatEd25519Public file.
func ParsePublic(raw []byte) ([]PublicKey, error) {
	keys, err := parseDoc(raw, FormatEd25519Public)
	if err != nil {
		return nil, err
	}
	out := make([]PublicKey, 0, len(keys))
	for _, k := range keys {
		der, err := onePEMBlock(k, "PUBLIC KEY")
		if err != nil {
			return nil, err
		}
		parsed, err := x509.ParsePKIXPublicKey(der)
		if err != nil {
			return nil, invalid("key %q: public_key is not a PKIX key", k.id)
		}
		pub, ok := parsed.(ed25519.PublicKey)
		if !ok {
			return nil, invalid("key %q: public_key is not an Ed25519 key", k.id)
		}
		out = append(out, PublicKey{ID: k.id, Key: pub, Created: k.created})
	}
	return out, nil
}

func onePEMBlock(k rawKey, blockType string) ([]byte, error) {
	block, rest := pem.Decode([]byte(k.material))
	if block == nil {
		return nil, invalid("key %q: not a PEM block", k.id)
	}
	if block.Type != blockType || len(block.Headers) != 0 {
		return nil, invalid("key %q: the PEM block must be a %q block", k.id, blockType)
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, invalid("key %q: more than one PEM block", k.id)
	}
	return block.Bytes, nil
}

func newest[T any](keys []T, created func(T) time.Time) int {
	best := 0
	for n := range keys {
		if created(keys[n]).After(created(keys[best])) {
			best = n
		}
	}
	return best
}
