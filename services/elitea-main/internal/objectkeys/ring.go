package objectkeys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// ProjectKeyLabel is the derivation label of the ring key that wraps the project
// keys.
const ProjectKeyLabel = "elitea/object-store/project-kek/v1"

// ProviderRing is the value of project_keys.provider for the vault key ring.
const ProviderRing = "ring"

// ErrUnwrap means a stored project key does not open: the row was changed, or it
// belongs to another project or version. When the ring lacks the key id of the
// row, the error also is a *vaultkey.UnknownKeyIDError that names it.
var ErrUnwrap = errors.New("objectkeys: the stored project key does not open")

// RingRoot wraps project keys under the vault master key ring.
type RingRoot struct{ sealer *vaultseal.Sealer }

var _ objcrypt.RootWrapper = (*RingRoot)(nil)

// NewRingRoot derives the wrapping keys from ring. The ring may be destroyed
// afterwards.
func NewRingRoot(ring *vaultkey.Ring) (*RingRoot, error) {
	sealer, err := vaultseal.New(ring, ProjectKeyLabel)
	if err != nil {
		return nil, fmt.Errorf("objectkeys: derive the root of the project keys: %w", err)
	}
	return &RingRoot{sealer: sealer}, nil
}

// KeyID is the active key id of the ring.
func (r *RingRoot) KeyID() string { return r.sealer.ActiveKeyID() }

// Wrap implements objcrypt.RootWrapper.
func (r *RingRoot) Wrap(_ context.Context, ref objcrypt.KeyRef, key []byte) (objcrypt.WrappedKey, error) {
	if !ref.Valid() || len(key) != objcrypt.KeySize {
		return objcrypt.WrappedKey{}, objcrypt.ErrInvalidKey
	}
	envelope := r.sealer.Seal(key, ringAAD(ref.Project.String(), int64(ref.Version)))
	return objcrypt.WrappedKey{RootKeyID: vaultseal.KeyID(envelope), Ciphertext: envelope}, nil
}

// Unwrap implements objcrypt.RootWrapper. The envelope itself names its key id,
// so wrapped.RootKeyID is not used.
func (r *RingRoot) Unwrap(_ context.Context, ref objcrypt.KeyRef, wrapped objcrypt.WrappedKey) ([]byte, error) {
	key, err := r.sealer.Open(wrapped.Ciphertext, ringAAD(ref.Project.String(), int64(ref.Version)))
	if err != nil {
		return nil, vaultseal.Refusal(ErrUnwrap, err)
	}
	return key, nil
}

// ringAAD binds a wrapped key to its project and version. Wrap, Unwrap and the
// rotation (Table) build it here, so they cannot drift.
func ringAAD(project string, version int64) []byte {
	encoded, _ := json.Marshal([]any{"object_project_key", ProjectKeyLabel, project, version})
	return encoded
}

// Table is the stored project keys for the vault key rotation. A row of another
// provider is not wrapped by the ring, so the rotation leaves it alone.
func Table() vaultseal.Table {
	return vaultseal.Table{
		Name: "object_project_keys", Label: ProjectKeyLabel, Relation: "elitea_storage.project_keys",
		Key: "id", KeyType: vaultseal.KeyUUID, Live: "provider = '" + ProviderRing + "'",
		Columns: []string{"wrapped_kek"}, KeyIDColumn: "root_key_id",
		Fields: []string{"project_guid::text", "version"},
		AAD: func(_ string, f []any) ([]byte, error) {
			text, err1 := vaultseal.String(f, 0)
			version, err2 := vaultseal.Int64(f, 1)
			if err := errors.Join(err1, err2); err != nil {
				return nil, err
			}
			project, err := objectids.ParseProjectID(text)
			if err != nil {
				return nil, vaultseal.ErrField
			}
			return ringAAD(project.String(), version), nil
		},
	}
}
