package objectroots

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
)

// Purpose names what a root wraps. It is part of every binding, so a key that is
// wrapped for another purpose under the same root key does not open here.
const Purpose = "elitea/object-store/project-kek/v1"

// Binding is the text that ties a wrapped project key to its project and its
// version: Purpose, the GUID of the project and the version. Providers hand it
// to the root as context or additional authenticated data, and none of it is
// secret.
func Binding(ref objcrypt.KeyRef) string {
	return Purpose + "|" + ref.Project.String() + "|" + strconv.FormatUint(uint64(ref.Version), 10)
}

// CheckKey refuses what is not a project key of the right size, or a reference
// without a project or a version.
func CheckKey(ref objcrypt.KeyRef, key []byte) error {
	if !ref.Valid() || len(key) != objcrypt.KeySize {
		return objcrypt.ErrInvalidKey
	}
	return nil
}

// CheckOpened refuses an unwrapped value that is not a project key.
func CheckOpened(provider, op string, key []byte) ([]byte, error) {
	if len(key) != objcrypt.KeySize {
		clear(key)
		return nil, NewError(ErrRefused, provider, op, "the root returned a value that is not a project key", 0, "")
	}
	return key, nil
}
