package objectkeys

import "fmt"

// ModeEnv is the one deployment setting of the encryption of private files
// (ADR-0063 decision 12).
const ModeEnv = "ELITEA_OBJECT_ENCRYPTION"

// Mode says whether new private files are encrypted. Reading does not depend on
// it: an encrypted file is always decrypted.
type Mode string

const (
	// ModeOff writes plain files, as before. It is the default. It is refused
	// once a project key exists, because new files would then be written in plain
	// text beside encrypted ones.
	ModeOff Mode = "off"
	// ModeOn encrypts every new file of a private class.
	ModeOn Mode = "on"
)

// ModeFromEnv reads the setting. Unset and empty are off. Any other value
// than off and on stops the start: a misspelling must not read as off.
func ModeFromEnv(lookup func(string) (string, bool)) (Mode, error) {
	switch value, _ := lookup(ModeEnv); Mode(value) {
	case "", ModeOff:
		return ModeOff, nil
	case ModeOn:
		return ModeOn, nil
	default:
		return "", fmt.Errorf("%s must be off or on (got %q)", ModeEnv, value)
	}
}
