package objectkeys

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The refusals of the start check. None carries key material.
var (
	// ErrRowsOfAnotherProvider: stored keys were wrapped by another root provider
	// than the configured one.
	ErrRowsOfAnotherProvider = errors.New("objectkeys: stored project keys were wrapped by another root provider")
	// ErrRootKeyUnavailable: the root does not open a stored project key. The
	// root key that wrapped it is not held by the provider, or the provider
	// cannot be reached.
	ErrRootKeyUnavailable = errors.New("objectkeys: the root provider does not open the stored project keys")
)

// census is what the start check reads from the table in one statement.
type census struct {
	keys      int64
	providers []string
	rootIDs   []string
}

const censusSQL = `
SELECT count(*)::bigint,
       coalesce(array_agg(DISTINCT provider ORDER BY provider), '{}'::text[]),
       coalesce(array_agg(DISTINCT root_key_id ORDER BY root_key_id), '{}'::text[])
  FROM elitea_storage.project_keys`

// oneKeyOfRootSQL reads one stored key that a root key wrapped. The project is
// read as text and parsed, so the statement needs no type of the GUID column.
const oneKeyOfRootSQL = `
SELECT project_guid::text, version, wrapped_kek
  FROM elitea_storage.project_keys
 WHERE root_key_id = $1
 ORDER BY version DESC, project_guid
 LIMIT 1`

// CheckStart is the check of the start of elitea-main. It stops the start, with a
// message that names the cause, when:
//
//   - a stored key was wrapped by another provider than the configured one
//     (ErrRowsOfAnotherProvider);
//   - the root does not open a stored key, for each root key id that wrapped one
//     (ErrRootKeyUnavailable). One key per root key id is opened, so a ring that
//     lacks an id, a Transit key that is gone and a KMS that cannot be reached
//     are all found at the start, and not by the first user.
//
// A database without the table has no keys. The unwrapped keys are cleared
// before CheckStart returns.
//
// It answers the number of project keys. With the setting off and keys present
// the start is NOT refused (an operator who must stop encrypted writing in a
// hurry still needs a running product): the caller then reads what is encrypted
// and refuses new private files, so the same checks of the root apply.
func CheckStart(ctx context.Context, db DB, mode Mode, provider string, root objcrypt.RootWrapper) (int64, error) {
	if mode != ModeOff && mode != ModeOn {
		return 0, fmt.Errorf("%s must be off or on", ModeEnv)
	}
	found, err := readCensus(ctx, db)
	if err != nil {
		return 0, err
	}
	if found.keys == 0 {
		return 0, nil
	}
	for _, stored := range found.providers {
		if stored != provider {
			return found.keys, fmt.Errorf("%w: stored under %s, configured %s; move the keys with the rewrap command first",
				ErrRowsOfAnotherProvider, strings.Join(found.providers, ", "), provider)
		}
	}
	if root == nil {
		return found.keys, errors.New("objectkeys: a root provider is required: project keys exist, and the vault key ring (ELITEA_KEYS_FILE or the application secret key) opens them")
	}
	for _, rootID := range found.rootIDs {
		if err := openOneKey(ctx, db, root, rootID); err != nil {
			return found.keys, err
		}
	}
	return found.keys, nil
}

func readCensus(ctx context.Context, db DB) (census, error) {
	var found census
	err := db.QueryRow(ctx, censusSQL).Scan(&found.keys, &found.providers, &found.rootIDs)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000") {
		return census{}, nil // the migration is not applied: no key exists
	}
	if err != nil {
		return census{}, fmt.Errorf("objectkeys: count the stored project keys: %w", err)
	}
	return found, nil
}

func openOneKey(ctx context.Context, db DB, root objcrypt.RootWrapper, rootID string) error {
	var (
		projectText string
		version     int32
		envelope    []byte
	)
	if err := db.QueryRow(ctx, oneKeyOfRootSQL, rootID).Scan(&projectText, &version, &envelope); err != nil {
		return fmt.Errorf("objectkeys: read a stored project key: %w", err)
	}
	project, err := objectids.ParseProjectID(projectText)
	if err != nil || version < 1 {
		return fmt.Errorf("%w: a stored key has no valid project or version", ErrRootKeyUnavailable)
	}
	ref := objcrypt.KeyRef{Project: project, Version: uint32(version)}
	key, err := root.Unwrap(ctx, ref, objcrypt.WrappedKey{RootKeyID: rootID, Ciphertext: envelope})
	if err != nil {
		return fmt.Errorf("%w: root key id %q: %w", ErrRootKeyUnavailable, rootID, err)
	}
	clear(key)
	return nil
}
