package objectkeys

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// maxCensusGroups bounds the check: one sample per provider and root key id.
const maxCensusGroups = 100

const censusSamples = `
SELECT DISTINCT ON (provider, root_key_id)
       provider, root_key_id, project_guid::text, version, wrapped_kek
  FROM elitea_storage.project_keys
 ORDER BY provider, root_key_id, version DESC, id
 LIMIT $1`

// ErrCannotOpen: a root that is configured does not open the stored keys that
// name it.
var ErrCannotOpen = errors.New("objectkeys: the configured root cannot open the stored project keys")

// StartCheck refuses a start whose roots cannot open the keys that are stored.
// For every provider and root key id that a stored row names it needs a root in
// roots (the active one and every readable one), and it opens one sample row of
// each. A provider that is gone from the configuration, a ring that lacks a key
// id, a Transit key that was deleted, a cloud identity that lost its right: each
// ends here, at the start, not at the first request for a project.
//
// The error is ErrProvider when no root is configured for a stored provider,
// otherwise ErrCannotOpen; it also is objectroots.ErrUnreachable or ErrRefused
// when the root said so, so the caller can retry the first and not the second.
// With no stored key the check passes.
func StartCheck(ctx context.Context, db RewrapDB, roots map[string]objcrypt.RootWrapper) error {
	rows, err := db.Query(ctx, censusSamples, maxCensusGroups)
	if err != nil {
		return fmt.Errorf("objectkeys: read the stored project keys: %w", err)
	}
	type sample struct {
		provider, rootKey, guid string
		version                 int32
		wrapped                 []byte
	}
	var samples []sample
	for rows.Next() {
		var s sample
		if err := rows.Scan(&s.provider, &s.rootKey, &s.guid, &s.version, &s.wrapped); err != nil {
			rows.Close()
			return fmt.Errorf("objectkeys: read the stored project keys: %w", err)
		}
		samples = append(samples, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("objectkeys: read the stored project keys: %w", err)
	}
	for _, s := range samples {
		root := roots[s.provider]
		if root == nil {
			return fmt.Errorf("%w: project keys are wrapped by %s, which is not configured", ErrProvider, s.provider)
		}
		project, err := objectids.ParseProjectID(s.guid)
		if err != nil || s.version < 1 {
			return errors.New("objectkeys: a project key row has a project or version that is not valid")
		}
		key, err := root.Unwrap(ctx, objcrypt.KeyRef{Project: project, Version: uint32(s.version)},
			objcrypt.WrappedKey{RootKeyID: s.rootKey, Ciphertext: s.wrapped})
		if err != nil {
			return fmt.Errorf("%w: provider %s, root key %s: %w", ErrCannotOpen, s.provider, s.rootKey, err)
		}
		clear(key)
	}
	return nil
}
