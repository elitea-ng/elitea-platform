package objectkeys

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

// The census takes up to three rows of every provider and root key id, of
// different projects where there are any, and the number of rows of the group.
// It has no limit on the groups: their number is the number of key versions in
// use, which is small, and a limit with an ORDER BY would leave out the
// providers that sort last.
const censusSamples = `
SELECT provider, root_key_id, project_guid::text, version, wrapped_kek, total
  FROM (SELECT provider, root_key_id, project_guid, version, wrapped_kek, id,
               row_number() OVER (PARTITION BY provider, root_key_id ORDER BY project_guid, version DESC, id) AS n,
               count(*)     OVER (PARTITION BY provider, root_key_id) AS total
          FROM elitea_storage.project_keys) AS ranked
 WHERE n <= 3
 ORDER BY provider, root_key_id, n`

// samplesPerGroup is the number of rows tried before a group is called bad.
const samplesPerGroup = 3

// CensusDB is what the start check reads with. The pool of the process is one,
// and so is every RewrapDB.
type CensusDB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ErrCannotOpen: a root that is configured refuses the stored keys that name
// it, or no root is configured for them.
var ErrCannotOpen = errors.New("objectkeys: the configured root cannot open the stored project keys")

// StartCheckResult is what the check found when it did not end in an error.
type StartCheckResult struct {
	// Keys is the number of stored project keys.
	Keys int64
	// Groups is the number of provider and root key id pairs that are stored.
	Groups int
	// Opened is the number of groups with a sample that opened.
	Opened int
	// Damaged lists the rows that a root said do not open, while the group is
	// otherwise fine (another sample opened) or the group has only that row. The
	// caller logs each with its project and version. Reads of those projects
	// fail closed; the installation is not held down by one project's key.
	Damaged []DamagedRow
	// Unreachable lists the providers that could not be reached, sorted. Their
	// groups were not checked; paths that need their keys fail closed until the
	// root is back (each read is an error, never a plain file).
	Unreachable []string
}

// DamagedRow names one stored project key that its root refused as a row.
type DamagedRow struct {
	Provider, RootKeyID string
	Project             objectids.ProjectID
	Version             uint32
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
// configuration (ErrProvider); a root that refuses (ErrCannotOpen, which also is
// objectroots.ErrRefused or ErrMisconfigured): a Transit key that was deleted, a
// cloud identity that lost its right; and a group in which none of up to three
// sampled rows opens, which means the key itself is wrong. Those are the same on
// every start and every retry.
//
// What does not: a root that cannot be reached (objectroots.ErrUnreachable); the
// provider is named in the result and its other groups are skipped. And a row
// that the root refuses as a row (ErrRowRefused, or a ring row that does not
// open) while a key of this group, or of another group, opens: that is a damaged
// key of one project. It is listed in Damaged, and reads of that project fail
// closed. When stored keys exist, none opens and no root was unreachable, the
// start is refused even if there is only one key: nothing here can read what is
// stored. With no stored key the check passes.
func StartCheck(ctx context.Context, db CensusDB, roots map[string]objcrypt.RootWrapper) (StartCheckResult, error) {
	var result StartCheckResult
	rows, err := db.Query(ctx, censusSamples)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000") {
		return result, nil // the migration is not applied: no key exists
	}
	if err != nil {
		return result, fmt.Errorf("objectkeys: read the stored project keys: %w", err)
	}
	type sample struct {
		provider, rootKey, guid string
		version                 int32
		wrapped                 []byte
	}
	type group struct {
		provider, rootKey string
		total             int64
		samples           []sample
	}
	var groups []*group
	for rows.Next() {
		var s sample
		var total int64
		if err := rows.Scan(&s.provider, &s.rootKey, &s.guid, &s.version, &s.wrapped, &total); err != nil {
			rows.Close()
			return result, fmt.Errorf("objectkeys: read the stored project keys: %w", err)
		}
		if n := len(groups); n == 0 || groups[n-1].provider != s.provider || groups[n-1].rootKey != s.rootKey {
			groups = append(groups, &group{provider: s.provider, rootKey: s.rootKey, total: total})
		}
		last := groups[len(groups)-1]
		last.samples = append(last.samples, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("objectkeys: read the stored project keys: %w", err)
	}
	result.Groups = len(groups)
	for _, g := range groups {
		result.Keys += g.total
	}
	for _, g := range groups {
		if roots[g.provider] == nil {
			return result, fmt.Errorf("%w: project keys are wrapped by %s, which is not configured", ErrProvider, g.provider)
		}
	}
	down := map[string]bool{}
	var noneOpened error
	for _, g := range groups {
		if down[g.provider] {
			continue
		}
		var damaged []DamagedRow
		var lastErr error
		opened := false
		for _, s := range g.samples[:min(len(g.samples), samplesPerGroup)] {
			project, err := objectids.ParseProjectID(s.guid)
			if err != nil || s.version < 1 {
				return result, errors.New("objectkeys: a project key row has a project or version that is not valid")
			}
			key, err := roots[g.provider].Unwrap(ctx, objcrypt.KeyRef{Project: project, Version: uint32(s.version)},
				objcrypt.WrappedKey{RootKeyID: s.rootKey, Ciphertext: s.wrapped})
			if err == nil {
				clear(key)
				opened = true
				break
			}
			if errors.Is(err, objectroots.ErrUnreachable) && !errors.Is(err, objectroots.ErrRefused) {
				down[g.provider] = true
				result.Unreachable = append(result.Unreachable, g.provider)
				lastErr = nil
				break
			}
			if !rowLevel(err) {
				return result, fmt.Errorf("%w: provider %s, root key %s: %w", ErrCannotOpen, g.provider, g.rootKey, err)
			}
			lastErr = err
			damaged = append(damaged, DamagedRow{Provider: g.provider, RootKeyID: g.rootKey, Project: project, Version: uint32(s.version)})
		}
		if down[g.provider] {
			continue
		}
		switch {
		case opened:
			result.Opened++
			result.Damaged = append(result.Damaged, damaged...)
		case g.total == 1:
			// One project's key that the root says does not open. It is listed,
			// and the start is refused below unless some other key opened.
			result.Damaged = append(result.Damaged, damaged...)
			noneOpened = lastErr
		default:
			return result, fmt.Errorf("%w: provider %s, root key %s: none of %d sampled keys opens: %w",
				ErrCannotOpen, g.provider, g.rootKey, len(damaged), lastErr)
		}
	}
	slices.Sort(result.Unreachable)
	// Stored keys, no key that opened, and no root that could not be reached:
	// nothing here can read what is stored, whatever the number of keys. One
	// damaged key beside keys that open is a warning for the caller to log.
	if result.Keys > 0 && result.Opened == 0 && len(result.Unreachable) == 0 && noneOpened != nil {
		return result, fmt.Errorf("%w: no stored project key opens: %w", ErrCannotOpen, noneOpened)
	}
	return result, nil
}

// rowLevel reports whether a root's answer is about the one wrapped key that was
// sent (a key that does not open for its project) and not about the root: a ring
// row that does not open, or a refusal of one row by a provider.
func rowLevel(err error) bool {
	return errors.Is(err, objectroots.ErrRowRefused) || errors.Is(err, ErrUnwrap)
}
