package objcrypt

import "errors"

// The errors of this package. They say which rule refused the object, and never
// carry a key, a data key or plaintext. Compare with errors.Is.
var (
	// ErrNotEncrypted: the bytes do not start with the magic, so this is not an
	// encrypted object.
	ErrNotEncrypted = errors.New("objcrypt: not an encrypted object")
	// ErrMalformedHeader: the bytes start with the magic, but the rest of the
	// header is short or holds a value that no writer makes.
	ErrMalformedHeader = errors.New("objcrypt: malformed object header")
	// ErrUnsupported: a format version or algorithm this release does not know.
	ErrUnsupported = errors.New("objcrypt: unsupported format version or algorithm")
	// ErrProjectMismatch: the object, the key and the caller do not name the
	// same project.
	ErrProjectMismatch = errors.New("objcrypt: the object belongs to another project")
	// ErrClassMismatch: the object is of another data class than the caller asks for.
	ErrClassMismatch = errors.New("objcrypt: the object belongs to another data class")
	// ErrKeyVersionMismatch: the key is not the version that the envelope names.
	ErrKeyVersionMismatch = errors.New("objcrypt: the key is not the version that wrapped the object")
	// ErrCorrupt: the object does not authenticate. It was changed, reordered or
	// shortened, or the key is wrong. It does not say which.
	ErrCorrupt = errors.New("objcrypt: the object does not authenticate")
	// ErrRange: the range is not inside the object.
	ErrRange = errors.New("objcrypt: the range is not inside the object")
	// ErrTooLarge: the object has more segments than the format can number.
	ErrTooLarge = errors.New("objcrypt: the object is too large for the format")
	// ErrInvalidKey: a key without a project or a version, or of a wrong size.
	ErrInvalidKey = errors.New("objcrypt: a project key needs a project, a version and 32 bytes")
	// ErrKeyDestroyed: the key was destroyed.
	ErrKeyDestroyed = errors.New("objcrypt: the project key was destroyed")
	// ErrInvalidClass: a writer needs a known data class.
	ErrInvalidClass = errors.New("objcrypt: unknown data class")
	// ErrClosed: a write after Close.
	ErrClosed = errors.New("objcrypt: write after close")
)
