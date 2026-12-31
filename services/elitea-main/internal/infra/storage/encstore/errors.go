package encstore

import (
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// The refusals of the encrypting store. None carries key material or plaintext.
// A refusal is never answered with the stored bytes, an empty object or a
// silent rewrite.
var (
	// ErrNoKey: a new object of a private class is not written, because the
	// project key could not be had. No key, no new object. The cause is wrapped
	// (objectkeys.ErrProjectGone for a project that is gone).
	ErrNoKey = errors.New("encstore: no project key, so no new object is written")
	// ErrKeyUnavailable: an encrypted object is not read, because the key that
	// wrapped it could not be had: the version is unknown, the project is gone,
	// or the root provider failed.
	ErrKeyUnavailable = errors.New("encstore: the key of the encrypted object is not available")
	// ErrUnreadable: the object starts like an encrypted object and is not one
	// that can be opened: its header is not valid.
	ErrUnreadable = errors.New("encstore: the encrypted object cannot be opened")
	// ErrObjectKeyMismatch: the envelope of the object names another project or
	// another data class than the one the caller is authorised for. Also
	// objcrypt.ErrProjectMismatch or objcrypt.ErrClassMismatch.
	ErrObjectKeyMismatch = errors.New("encstore: object_key_mismatch: the object belongs to another project or data class")
	// ErrWritesRefused: a new object of a private class is not written, because
	// the setting is off while project keys exist. Writing it in plain text beside
	// encrypted files is decided by nobody; set ELITEA_OBJECT_ENCRYPTION=on, or
	// roll back to a state that encrypts, to write again.
	ErrWritesRefused = errors.New("encstore: new private files are not written: object encryption is off while project keys exist (ELITEA_OBJECT_ENCRYPTION=on writes encrypted files again)")
	// ErrPresignNotAvailable: no presigned address for private content. It is
	// storage.ErrNotSupported, so a caller that falls back for a backend without
	// presigning falls back here too, to Main.
	ErrPresignNotAvailable = fmt.Errorf("%w: private content has no presigned address", storage.ErrNotSupported)
	// ErrMultipartNotAvailable: multipart_not_available. A client multipart
	// upload writes its parts to the final key, so nothing could encrypt them. It
	// is storage.ErrNotSupported too.
	ErrMultipartNotAvailable = fmt.Errorf("%w: multipart_not_available: a client multipart upload is not available for private content", storage.ErrNotSupported)
)
