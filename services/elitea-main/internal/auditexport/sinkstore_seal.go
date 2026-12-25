package auditexport

// The sealed secrets of the administrator export sinks (ADR-0058 section 6
// "Sink registry", story E4.3a, issue 2390).
//
// An operator sink reads its secrets from files the operator mounts. An
// administrator sink is created at run time, so its secrets are stored in
// elitea_runtime.audit_export_sink_secrets (shared 0380), one row per
// (sink, secret name). This file is the only code that seals or opens one:
//
//   - AES-256-GCM under a key derived from the vault master key ring by
//     internal/vaultseal (the key that the Microsoft app registry also
//     derives from, under its own label), in the envelope that names the
//     key id, so the vault key rotation re-seals the rows
//     (SinkSecretsTable, listed in internal/vaultrotation);
//   - the additional data binds the ciphertext to its sink id, its secret
//     name and its key version: copied to another sink or another name, it
//     does not open;
//   - the project vault (the configuration secret sealer of the API) is not
//     used: a project viewer can read a project's configuration, and a
//     platform-wide credential cannot live there.
//
// No error or log line of this file carries a secret, a key or a
// ciphertext; errors name the secret by its name only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// SinkSecretKeyLabel is the HKDF label of the sink secrets' custody key.
const SinkSecretKeyLabel = "elitea/audit-export-sink-secrets/v1"

// currentSinkSecretKeyVersion is the key version new ciphertext is sealed
// under; a row records it and the additional data binds it.
const currentSinkSecretKeyVersion = 1

// Refusals of the sealed store. They name no value.
var (
	// ErrSinkSecretKeyUnavailable: the vault master key ring is not held,
	// so no sink secret can be sealed or opened (fail closed).
	ErrSinkSecretKeyUnavailable = errors.New("the vault master key is not held, so an export sink secret cannot be sealed or opened (ELITEA_VAULT_KEYRING_FILE or SECRETS_MASTER_KEY)")
	// ErrSinkSecretIntegrity: a stored ciphertext does not open with its
	// row's additional data.
	ErrSinkSecretIntegrity = errors.New("an export sink secret does not match its record")
)

// SinkSecret is a sink secret in memory. It redacts itself in every
// format, log and JSON encoding; the only way to the bytes is Reveal.
type SinkSecret struct{ value []byte }

// NewSinkSecret wraps a plaintext. The bytes are copied.
func NewSinkSecret(value []byte) SinkSecret {
	return SinkSecret{value: append([]byte(nil), value...)}
}

// Reveal returns the plaintext. Only the sealed store and the sink builder
// call it.
func (s SinkSecret) Reveal() []byte { return s.value }

// Empty reports no value.
func (s SinkSecret) Empty() bool { return len(s.value) == 0 }

const redactedSecret = "[redacted]"

// String implements fmt.Stringer.
func (SinkSecret) String() string { return redactedSecret }

// GoString implements fmt.GoStringer (%#v).
func (SinkSecret) GoString() string { return redactedSecret }

// Format implements fmt.Formatter, so no verb prints the value.
func (SinkSecret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redactedSecret)) }

// MarshalJSON implements json.Marshaler.
func (SinkSecret) MarshalJSON() ([]byte, error) { return json.Marshal(redactedSecret) }

// MarshalText implements encoding.TextMarshaler.
func (SinkSecret) MarshalText() ([]byte, error) { return []byte(redactedSecret), nil }

// LogValue implements slog.LogValuer.
func (SinkSecret) LogValue() slog.Value { return slog.StringValue(redactedSecret) }

// sinkSecretAAD is the additional data of one sealed sink secret.
func sinkSecretAAD(sinkID, name string, keyVersion int) []byte {
	encoded, _ := json.Marshal([]any{"audit_export_sink_secret", SinkSecretKeyLabel, sinkID, name, keyVersion})
	return encoded
}

// SinkSecretSealer seals and opens the sink secrets. A nil sealer refuses
// every call with ErrSinkSecretKeyUnavailable.
type SinkSecretSealer struct {
	aead *vaultseal.Sealer
}

// NewSinkSecretSealer derives the custody key from ring. A nil ring gives
// a nil sealer and no error: the deployment has no vault master key, and
// every write that carries a secret is then refused.
func NewSinkSecretSealer(ring *vaultkey.Ring) (*SinkSecretSealer, error) {
	if ring == nil {
		return nil, nil
	}
	aead, err := vaultseal.New(ring, SinkSecretKeyLabel)
	if err != nil {
		return nil, fmt.Errorf("auditexport: derive the sink secret custody key: %w", err)
	}
	return &SinkSecretSealer{aead: aead}, nil
}

func (s *SinkSecretSealer) seal(sinkID, name string, plaintext []byte) ([]byte, error) {
	if s == nil || s.aead == nil {
		return nil, ErrSinkSecretKeyUnavailable
	}
	return s.aead.Seal(plaintext, sinkSecretAAD(sinkID, name, currentSinkSecretKeyVersion)), nil
}

func (s *SinkSecretSealer) open(sinkID, name string, keyVersion int, ciphertext []byte) ([]byte, error) {
	if s == nil || s.aead == nil {
		return nil, ErrSinkSecretKeyUnavailable
	}
	plaintext, err := s.aead.Open(ciphertext, sinkSecretAAD(sinkID, name, keyVersion))
	if err != nil {
		return nil, fmt.Errorf("secret %s: %w", name, vaultseal.Refusal(ErrSinkSecretIntegrity, err))
	}
	return plaintext, nil
}

// SinkSecretsTable is the sink secrets' table for the vault key rotation.
func SinkSecretsTable() vaultseal.Table {
	return vaultseal.Table{
		Name: "audit_export_sink_secrets", Label: SinkSecretKeyLabel, Relation: "elitea_runtime.audit_export_sink_secrets",
		Key: "id", KeyType: vaultseal.KeyUUID,
		Columns: []string{"ciphertext"},
		Fields:  []string{"sink_id::text", "name", "key_version"},
		AAD: func(_ string, f []any) ([]byte, error) {
			sinkID, err1 := vaultseal.String(f, 0)
			name, err2 := vaultseal.String(f, 1)
			version, err3 := vaultseal.Int64(f, 2)
			if err := errors.Join(err1, err2, err3); err != nil {
				return nil, err
			}
			return sinkSecretAAD(sinkID, name, int(version)), nil
		},
	}
}

// upsertSinkSecretSQL stores one sealed secret ($1 sink id, $2 name, $3
// ciphertext, $4 key version, $5 actor).
const upsertSinkSecretSQL = `
INSERT INTO elitea_runtime.audit_export_sink_secrets (sink_id, name, ciphertext, key_version, updated_by, updated_at)
VALUES ($1::uuid, $2, $3, $4, $5, clock_timestamp())
ON CONFLICT (sink_id, name) DO UPDATE
   SET ciphertext = EXCLUDED.ciphertext, key_version = EXCLUDED.key_version,
       updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`

// putSinkSecret seals plaintext for (sinkID, name) and stores it in tx.
func (s *SinkSecretSealer) putSinkSecret(ctx context.Context, tx pgx.Tx, sinkID, name string, plaintext []byte, actor objectids.UserID) error {
	ciphertext, err := s.seal(sinkID, name, plaintext)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, upsertSinkSecretSQL, sinkID, name, ciphertext, currentSinkSecretKeyVersion, actorID(actor)); err != nil {
		return fmt.Errorf("store the export sink secret %s: %w", name, err)
	}
	return nil
}

// sinkSecretsSQL reads a sink's sealed secrets ($1 sink id).
const sinkSecretsSQL = `
SELECT name, key_version, ciphertext
  FROM elitea_runtime.audit_export_sink_secrets
 WHERE sink_id = $1::uuid
 ORDER BY name`

// openSinkSecrets opens every secret of sinkID. The caller clears the
// returned bytes.
func (s *SinkSecretSealer) openSinkSecrets(ctx context.Context, q RowsQuerier, sinkID string) (map[string][]byte, error) {
	rows, err := q.Query(ctx, sinkSecretsSQL, sinkID)
	if err != nil {
		return nil, fmt.Errorf("read the export sink secrets: %w", err)
	}
	type sealed struct {
		name       string
		version    int
		ciphertext []byte
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sealed, error) {
		var r sealed
		return r, row.Scan(&r.name, &r.version, &r.ciphertext)
	})
	if err != nil {
		return nil, fmt.Errorf("read the export sink secrets: %w", err)
	}
	out := make(map[string][]byte, len(stored))
	for _, r := range stored {
		plaintext, err := s.open(sinkID, r.name, r.version, r.ciphertext)
		if err != nil {
			clearSecrets(out)
			return nil, err
		}
		out[r.name] = plaintext
	}
	return out, nil
}

// SinkSecretOpener opens an administrator sink's secrets for the sink
// builder.
type SinkSecretOpener interface {
	OpenSinkSecrets(ctx context.Context, sinkID string) (map[string][]byte, error)
}

// SealedSinkSecrets is the SinkSecretOpener of the export: one query per
// build of a sink (a build happens when the record's version moves).
type SealedSinkSecrets struct {
	DB     RowsQuerier
	Sealer *SinkSecretSealer
}

// OpenSinkSecrets implements SinkSecretOpener.
func (s SealedSinkSecrets) OpenSinkSecrets(ctx context.Context, sinkID string) (map[string][]byte, error) {
	if s.Sealer == nil {
		return nil, ErrSinkSecretKeyUnavailable
	}
	if s.DB == nil {
		return nil, errors.New("auditexport: the sink secrets need the platform database")
	}
	return s.Sealer.openSinkSecrets(ctx, s.DB, sinkID)
}

func clearSecrets(m map[string][]byte) {
	for name, b := range m {
		clear(b)
		delete(m, name)
	}
}

// actorID is a user id column value: NULL for no user.
func actorID(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	return &id
}
