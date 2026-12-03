// Package keys loads the security signal keys of Main from mounted files
// (ADR-0058 decision 7 "Key custody" and "Key bootstrap", story E0.14a,
// issue #2560).
//
// The five keys of the ADR, and which of them Main holds:
//
//   - the deployment HMAC key (KindDeploymentHMAC): Main; the keyed
//     dedup_key and digests of the signal ledger;
//   - the gateway content digest key (KindGatewayContentDigest): the gateway
//     only (E0.14d); its format is defined here so both sides agree;
//   - the gateway signing key pair (KindGatewaySigning): the private key in
//     the gateway, the public keys in Main, two accepted during a rotation;
//   - the checkpoint, epoch link and reference signing key (KindSigning):
//     Main, Ed25519, one key id on each signature;
//   - the per-sink pseudonym keys of operator sinks (KindSinkPseudonym):
//     Main, one key file per named sink.
//
// Every key is read from a file named by an environment variable: never
// from a variable's value and never from the database. The chart renders no
// key material; the Secrets, their mounts and the bootstrap Job are E0.14b
// and E0.14c.
//
// A missing key never stops Main. Load never fails: a key whose variable is
// unset or whose file is absent is "missing", a file that does not parse
// (a short secret, a bad PEM) is "invalid" and behaves as missing. The
// feature that needs the key is off, KeyPosture names the key, and a log
// line and a counter record each change of state. Files are read again by
// Set.Refresh (the server calls it every ReloadInterval), never by the key
// accessors; a later failed read keeps the last good keys.
//
// Key bytes never appear in a log line, an error or a metric label: errors
// name the file's field and the key id only.
package keys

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

// Kind is one of the five keys of ADR-0058 decision 7.
type Kind string

const (
	KindDeploymentHMAC       Kind = "deployment_hmac"
	KindGatewayContentDigest Kind = "gateway_content_digest"
	KindGatewaySigning       Kind = "gateway_signing"
	KindSigning              Kind = "signing"
	KindSinkPseudonym        Kind = "sink_pseudonym"
)

// Kinds is every key kind, in a fixed order.
var Kinds = []Kind{KindDeploymentHMAC, KindGatewayContentDigest, KindGatewaySigning, KindSigning, KindSinkPseudonym}

// The environment variables that name Main's key files. Each names a file
// (or, for the sink keys, a directory) that a Secret is mounted at; the
// chart sets them in E0.14c (#2639). The gateway's own variables are in
// testdata/key-formats.json and E0.14d (#2640).
const (
	// HMACKeyFileEnv names the deployment HMAC key file (FormatSymmetric).
	HMACKeyFileEnv = "ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE"
	// SigningKeyFileEnv names the checkpoint, epoch link and reference
	// signing key file (FormatEd25519Private).
	SigningKeyFileEnv = "ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE"
	// GatewayPublicKeysFileEnv names the gateway's signing public keys
	// (FormatEd25519Public).
	GatewayPublicKeysFileEnv = "ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE"
	// SinkKeysDirEnv names the directory of the operator sinks' pseudonym
	// key files: <dir>/<sink name>.json, each FormatSymmetric.
	SinkKeysDirEnv = "ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR"
	// SinkNamesEnv lists the operator sinks that need a pseudonym key,
	// separated by commas. A sink not listed has no posture entry.
	SinkNamesEnv = "ELITEA_SECURITY_SIGNALS_SINK_NAMES"
)

// Format is the on-disk format of a key file.
type Format string

const (
	// FormatSymmetric is a JSON key file of HMAC secrets:
	//
	//	{"keys":[{"id":"2026-12-a1b2","secret":"<32 or more bytes>","created":"2026-12-03T00:00:00Z"}]}
	//
	// The secret is used as the bytes of the string. A generated secret is
	// 32 random bytes written in base64 (44 characters).
	FormatSymmetric Format = "symmetric"
	// FormatEd25519Private is a JSON key file of Ed25519 private keys, each
	// a PEM "PRIVATE KEY" block (PKCS#8):
	//
	//	{"keys":[{"id":"2026-12-a1b2","private_key":"-----BEGIN PRIVATE KEY-----\n...","created":"..."}]}
	FormatEd25519Private Format = "ed25519_private"
	// FormatEd25519Public is a JSON key file of Ed25519 public keys, each a
	// PEM "PUBLIC KEY" block (PKIX):
	//
	//	{"keys":[{"id":"2026-12-a1b2","public_key":"-----BEGIN PUBLIC KEY-----\n...","created":"..."}]}
	FormatEd25519Public Format = "ed25519_public"
)

const (
	// MaxKeys is how many keys a file may hold: the current key and the one
	// being retired (or introduced). The newest by created signs; every key
	// listed verifies.
	MaxKeys = 2
	// MinSecretBytes is the shortest accepted HMAC secret.
	MinSecretBytes = 32
	// maxSecretBytes bounds a secret.
	maxSecretBytes = 1024
	// maxFileBytes bounds a key file.
	maxFileBytes = 64 << 10
	// ReloadInterval is how often a key file is read again.
	ReloadInterval = 30 * time.Second
	// reservedKeyID is the prefix of the ledger's unkeyed marker
	// (securitysignal.FallbackKeyID); no key may carry it.
	reservedKeyID = "nokey"
)

// keyIDPattern is the key id grammar: at most 32 characters, so
// "<key id>:<64 hex>" fits the 128 characters of a dedup_key.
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

// ErrInvalidKeyFile marks every refusal of a key file's content.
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

// parseDoc checks the shape shared by every format: one JSON document of 1
// to MaxKeys keys, each id in the grammar and distinct, each created an RFC
// 3339 time and distinct, each holding exactly the material field of its
// format. Errors never quote the material.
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
			// A private key in a public key file, or a secret in a PEM file,
			// is refused rather than ignored.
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

// onePEMBlock is the DER of the one PEM block of the wanted type in the
// key's material, with nothing but white space around it.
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

// newest is the index of the key with the latest created time.
func newest[T any](keys []T, created func(T) time.Time) int {
	best := 0
	for n := range keys {
		if created(keys[n]).After(created(keys[best])) {
			best = n
		}
	}
	return best
}
