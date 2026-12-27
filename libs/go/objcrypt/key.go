package objcrypt

import (
	"fmt"
	"io"
	"math"
	"sync"

	aeadsubtle "github.com/tink-crypto/tink-go/v2/aead/subtle"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// KeySize is the size of a project key and of a data key in bytes.
const KeySize = 32

// MaxKeyVersion is the largest version of a project key. The envelope has room
// for more, but the version is stored in a PostgreSQL integer.
const MaxKeyVersion = math.MaxInt32

// KeyRef names one version of the key of one project.
type KeyRef struct {
	Project objectids.ProjectID
	Version uint32
}

// Valid reports a reference with a project and a version.
func (r KeyRef) Valid() bool {
	return r.Project.Valid() && r.Version >= 1 && r.Version <= MaxKeyVersion
}

// ProjectKey is one version of the key of one project, in memory. It wraps the
// data keys of the objects. It is safe for concurrent use and never prints its
// bytes.
//
// Destroy overwrites the bytes that this value holds. The Go runtime and the
// cipher keep short-lived copies that nobody can overwrite, so Destroy limits
// how long a key stays in memory; it does not prove that no copy is left.
type ProjectKey struct {
	ref KeyRef

	mu        sync.RWMutex
	key       [KeySize]byte
	destroyed bool
}

// NewProjectKey copies key. The caller clears its own bytes.
func NewProjectKey(ref KeyRef, key []byte) (*ProjectKey, error) {
	if !ref.Valid() || len(key) != KeySize {
		return nil, ErrInvalidKey
	}
	k := &ProjectKey{ref: ref}
	copy(k.key[:], key)
	return k, nil
}

// Ref names the project and the version of the key.
func (k *ProjectKey) Ref() KeyRef { return k.ref }

// Clone is an independent copy: Destroy of one does not change the other.
func (k *ProjectKey) Clone() (*ProjectKey, error) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.destroyed {
		return nil, ErrKeyDestroyed
	}
	return &ProjectKey{ref: k.ref, key: k.key}, nil
}

// Destroy overwrites the key. Every later use of it fails with ErrKeyDestroyed.
func (k *ProjectKey) Destroy() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.key[:])
	k.destroyed = true
}

// Format implements fmt.Formatter, so that no verb prints the key.
func (k *ProjectKey) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "objcrypt.ProjectKey[redacted]")
}

func (k *ProjectKey) wrap(dataKey, aad []byte) ([]byte, error) {
	aead, err := k.aead()
	if err != nil {
		return nil, err
	}
	wrapped, err := aead.Encrypt(dataKey, aad)
	if err != nil || len(wrapped) != wrappedKeySize {
		return nil, fmt.Errorf("objcrypt: wrap a data key: %w", ErrInvalidKey)
	}
	return wrapped, nil
}

func (k *ProjectKey) unwrap(wrapped, aad []byte) ([]byte, error) {
	aead, err := k.aead()
	if err != nil {
		return nil, err
	}
	dataKey, err := aead.Decrypt(wrapped, aad)
	if err != nil || len(dataKey) != KeySize {
		return nil, ErrCorrupt
	}
	return dataKey, nil
}

func (k *ProjectKey) aead() (*aeadsubtle.AESGCM, error) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.destroyed {
		return nil, ErrKeyDestroyed
	}
	aead, err := aeadsubtle.NewAESGCM(k.key[:])
	if err != nil {
		return nil, ErrInvalidKey
	}
	return aead, nil
}
