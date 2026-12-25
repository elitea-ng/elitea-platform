package objcrypt

import "context"

// WrappedKey is a project key as it is stored: encrypted under a root key.
type WrappedKey struct {
	// RootKeyID names the root key, or its version, that wrapped the key.
	RootKeyID string
	// Ciphertext is the form of the provider. Only the same provider opens it.
	Ciphertext []byte
}

// RootWrapper is the root of the keys: it wraps project keys and nothing else.
// An implementation binds the wrapped key to ref, so a key that is copied to
// another project or version does not open. Its errors never carry key material.
type RootWrapper interface {
	// Wrap encrypts key under the active root key.
	Wrap(ctx context.Context, ref KeyRef, key []byte) (WrappedKey, error)
	// Unwrap opens what Wrap made for the same ref. The caller clears the result.
	Unwrap(ctx context.Context, ref KeyRef, wrapped WrappedKey) ([]byte, error)
	// KeyID is the active root key.
	KeyID() string
}
