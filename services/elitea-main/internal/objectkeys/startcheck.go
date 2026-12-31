package objectkeys

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// The census takes one sample per provider and root key id. It has no limit:
// the number of groups is the number of key versions in use, which is small, and
// a limit with an ORDER BY would leave out the providers that sort last.
const censusSamples = `
SELECT DISTINCT ON (provider, root_key_id)
       provider, root_key_id, project_guid::text, version, wrapped_kek
  FROM elitea_storage.project_keys
 ORDER BY provider, root_key_id, version DESC, id`

// ErrCannotOpen: a root that is configured refuses the stored keys that name
// it, or no root is configured for them.
var ErrCannotOpen = errors.New("objectkeys: the configured root cannot open the stored project keys")

// StartCheckResult is what the check found when it did not end in an error.
type StartCheckResult struct {
	// Groups is the number of provider and root key id pairs that are stored.
	Groups int
	// Opened is the number of groups whose sample opened.
	Opened int
	// Unreachable lists the providers that could not be reached, sorted. Their
	// groups were not checked; paths that need their keys fail closed until the
	// root is back (each read is an error, never a plain file).
	Unreachable []string
}

// Degraded reports that a root could not be reached. The caller starts anyway,
// logs it and lets the metric of the roots count it (the check calls the same
// instrumented roots as the service): readiness never depends on a root.
func (r StartCheckResult) Degraded() bool { return len(r.Unreachable) > 0 }

// StartCheck looks at the roots before the service takes traffic. For every
// provider and root key id that a stored row names it needs a root in roots (the
// active one and every readable one), and it opens one sample row of each.
//
// What stops the start (the error): a provider that is gone from the
// configuration (ErrProvider), and a root that answers and says no to a sample
// (ErrCannotOpen, which also is objectroots.ErrRefused or ErrMisconfigured or
// ErrRowRefused): a Transit key that was deleted, a cloud identity that lost its
// right, a ring that lacks a key id. Those are the same on every start and
// every retry, and a service that started would fail at the first request for a
// project.
//
// What does not: a root that cannot be reached (objectroots.ErrUnreachable). A
// healthy installation does not stop because a cloud has a bad minute. The
// provider is named in the result, the rest of its groups are skipped (one
// failure is enough to know), and the paths that need those keys fail closed
// when they are used. With no stored key the check passes.
func StartCheck(ctx context.Context, db RewrapDB, roots map[string]objcrypt.RootWrapper) (StartCheckResult, error) {
	var result StartCheckResult
	rows, err := db.Query(ctx, censusSamples)
	if err != nil {
		return result, fmt.Errorf("objectkeys: read the stored project keys: %w", err)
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
			return result, fmt.Errorf("objectkeys: read the stored project keys: %w", err)
		}
		samples = append(samples, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("objectkeys: read the stored project keys: %w", err)
	}
	result.Groups = len(samples)
	down := map[string]bool{}
	for _, s := range samples {
		root := roots[s.provider]
		if root == nil {
			return result, fmt.Errorf("%w: project keys are wrapped by %s, which is not configured", ErrProvider, s.provider)
		}
	}
	for _, s := range samples {
		if down[s.provider] {
			continue
		}
		project, err := objectids.ParseProjectID(s.guid)
		if err != nil || s.version < 1 {
			return result, errors.New("objectkeys: a project key row has a project or version that is not valid")
		}
		key, err := roots[s.provider].Unwrap(ctx, objcrypt.KeyRef{Project: project, Version: uint32(s.version)},
			objcrypt.WrappedKey{RootKeyID: s.rootKey, Ciphertext: s.wrapped})
		switch {
		case err == nil:
			clear(key)
			result.Opened++
		case errors.Is(err, objectroots.ErrUnreachable) && !errors.Is(err, objectroots.ErrRefused):
			down[s.provider] = true
			result.Unreachable = append(result.Unreachable, s.provider)
		default:
			return result, fmt.Errorf("%w: provider %s, root key %s: %w", ErrCannotOpen, s.provider, s.rootKey, err)
		}
	}
	slices.Sort(result.Unreachable)
	return result, nil
}
