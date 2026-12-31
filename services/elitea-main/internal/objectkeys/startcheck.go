package objectkeys

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
)

// CheckStart is the check of the start of elitea-main. roots holds every
// configured provider. It stops the start, with a message that names the cause,
// when a stored key names a provider that has no root here (ErrProvider), or
// when a root refuses (key gone, identity without the right) or none of the up
// to three sampled keys under a root key opens (ErrCannotOpen); see StartCheck.
//
// It does not stop the start when a root cannot be reached, or when one key is
// damaged beside keys that open: both are in the result for the caller to log,
// and the reads that need them fail closed. Readiness never depends on a root.
//
// With the setting off and keys present the start is NOT refused (an operator
// who must stop encrypted writing in a hurry still needs a running product): the
// caller then reads what is encrypted and refuses new private files, so the same
// checks of the root apply. A database without the table has no keys.
func CheckStart(ctx context.Context, db CensusDB, mode Mode, roots map[string]objcrypt.RootWrapper) (StartCheckResult, error) {
	if mode != ModeOff && mode != ModeOn {
		return StartCheckResult{}, fmt.Errorf("%s must be off or on", ModeEnv)
	}
	return StartCheck(ctx, db, roots)
}
