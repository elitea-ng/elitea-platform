package projectbackup

import "errors"

// The refusals of the archive code. They carry no text of the archive: what a
// hostile file says never reaches a message.
var (
	// ErrUnreadable: the file is not an archive of this format.
	ErrUnreadable = errors.New("projectbackup: the archive cannot be read")
	// ErrUnsupportedVersion: the major version of the archive is higher.
	ErrUnsupportedVersion = errors.New("projectbackup: the archive has an unsupported version")
	// ErrLimits: a limit of size, count or ratio was passed.
	ErrLimits = errors.New("projectbackup: the archive passes a limit")
	// ErrPassphraseRequired: the archive is encrypted and no key was given.
	ErrPassphraseRequired = errors.New("projectbackup: the archive needs a passphrase")
	// ErrPassphraseWrong: the key does not open the archive.
	ErrPassphraseWrong = errors.New("projectbackup: the passphrase does not open the archive")
	// ErrPassphraseWeak: the passphrase is too short.
	ErrPassphraseWeak = errors.New("projectbackup: the passphrase is too short")
	// ErrScan: a text could not be scanned for secrets.
	ErrScan = errors.New("projectbackup: a text could not be checked for secrets")
	// ErrTargetSuspended: the project that the restore writes into is suspended.
	ErrTargetSuspended = errors.New("projectbackup: the target project is suspended")
	// ErrSecretsNotEncrypted: a file that is not encrypted holds an entry of
	// passwords and keys. Such an archive is never read: a value does not travel
	// in clear.
	ErrSecretsNotEncrypted = errors.New("projectbackup: an archive that is not encrypted holds passwords and keys")
	// ErrCanceled: the job was cancelled.
	ErrCanceled = errors.New("projectbackup: the job was cancelled")
)
