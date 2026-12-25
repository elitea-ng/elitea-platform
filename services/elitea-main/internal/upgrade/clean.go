package upgrade

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The clean-up after the keep time (ADR-0068, story 28). CleanParts is the
// order and the safety rules; the parts that touch a database, a store or NATS
// are small interfaces, made in cmd/elitea-migrate.

// ErrKeysKept is what a VectorCleaner answers when it cannot remove the numeric
// keys of the vector points. The clean-up logs it and goes on: the numbers stay
// in the points, which is harmless, and not removing them is the safe side.
var ErrKeysKept = errors.New("the numeric keys of the vector points stay")

// ErrStateGone is what ObjectCleaner.LiveGUIDs answers when the state tables are
// already dropped. The tables go last, after the old names and the abandoned
// objects, so the step was done before and only its record is missing.
var ErrStateGone = errors.New("the state tables of the object copies are gone")

// ObjectCleaner removes what the stored-object passes left. The names it works
// on come from the state tables of the converted database.
type ObjectCleaner interface {
	// LiveGUIDs are the project GUIDs that the state tables list: the prefixes
	// that the platform uses now. It answers ErrStateGone for tables that are
	// dropped.
	LiveGUIDs(ctx context.Context) (map[string]bool, error)
	// RemoveOldNames deletes the objects under the old project numbers. It stops
	// with an error for a project whose two names were not proven equal.
	RemoveOldNames(ctx context.Context) (objects int64, err error)
	// RemoveAbandoned deletes the objects under the GUIDs in prefixes that are
	// not in keep.
	RemoveAbandoned(ctx context.Context, prefixes []string, keep map[string]bool) (objects int64, err error)
	// DropState drops the state tables of the copy.
	DropState(ctx context.Context) error
}

// VectorCleaner removes the numeric keys from the vector points.
type VectorCleaner interface {
	RemoveNumberKeys(ctx context.Context) error
}

// CounterCleaner removes the budget counters in the form before the switch.
type CounterCleaner interface {
	RemoveOldCounters(ctx context.Context) (removed int, err error)
}

// DatabaseCleaner lists and drops databases with the admin role.
type DatabaseCleaner interface {
	Exists(ctx context.Context, name string) (bool, error)
	// WithPrefix lists the databases whose name starts with prefix.
	WithPrefix(ctx context.Context, prefix string) ([]string, error)
	// Drop drops a database and ends its sessions.
	Drop(ctx context.Context, name string) error
}

// CleanParts is the Cleaner. A nil Vectors or Counters says that the deployment
// has no such component.
type CleanParts struct {
	Objects   ObjectCleaner
	Vectors   VectorCleaner
	Counters  CounterCleaner
	Databases DatabaseCleaner
}

var _ Cleaner = CleanParts{}

// Names of the steps in the ledger, so a repeat does the work once.
const (
	cleanKind     = "cleanup-done"
	cleanObjects  = "objects"
	cleanVectors  = "vectors"
	cleanCounters = "counters"
)

// Cleanup does the clean-up of env.Run, which the orchestrator took from the
// state database.
//
//   - A finished run: the old names of the objects, the numeric vector keys, the
//     old counters, the objects of attempts that did not finish, the copies of
//     failed runs, the old databases, and what the run saved.
//   - A returned run: only what a failed attempt left: its objects, and its
//     copies that could not be dropped. The platform runs on the original, which
//     is never touched, and what a retry needs stays.
//
// Every part is tried. A part that fails is tried again the next day, and the run
// is not marked cleaned.
func (p CleanParts) Cleanup(ctx context.Context, env Env) error {
	run := env.Run
	switch run.State {
	case StateFinished:
		return p.cleanFinished(ctx, env)
	case StateReturned:
		return p.cleanReturned(ctx, env)
	default:
		return fmt.Errorf("upgrade: the clean-up got run %s in the state %q", run.ID, run.State)
	}
}

func (p CleanParts) cleanFinished(ctx context.Context, env Env) error {
	run := env.Run
	if run.Swapped.IsZero() {
		return fmt.Errorf("upgrade: run %s is finished and the names were never swapped; the clean-up will not drop a database", run.ID)
	}
	done, err := env.Ledger.Saved(ctx, ScopeRun, cleanKind)
	if err != nil {
		return fmt.Errorf("read the clean-up record: %w", err)
	}
	mark := func(step string) error {
		_, err := env.Ledger.SaveOnce(ctx, ScopeRun, cleanKind, step, []byte("1"))
		return err
	}
	var failed []error
	do := func(step string, fn func() error) {
		if _, ok := done[step]; ok {
			return
		}
		if err := fn(); err != nil {
			env.Log.ErrorContext(ctx, "a part of the clean-up failed; it is tried again tomorrow", "part", step, "err", err)
			failed = append(failed, fmt.Errorf("%s: %w", step, err))
			return
		}
		if err := mark(step); err != nil {
			failed = append(failed, fmt.Errorf("%s: record: %w", step, err))
		}
	}

	do(cleanObjects, func() error { return p.cleanObjects(ctx, env, true) })
	do(cleanVectors, func() error { return p.cleanVectors(ctx, env) })
	do(cleanCounters, func() error { return p.cleanCounters(ctx, env) })
	if err := p.dropFailed(ctx, env); err != nil {
		failed = append(failed, err)
	}
	// The old databases go last: they are the backup until everything else is done.
	if len(failed) == 0 {
		if err := p.dropOld(ctx, env); err != nil {
			failed = append(failed, err)
		}
	} else {
		env.Log.WarnContext(ctx, "the old databases stay until every other part of the clean-up has worked")
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	// What the run saved is no use now. The record of the run stays: it says that
	// the clean-up happened, and the mode check does not need it.
	if f, ok := env.Ledger.(Forgetter); ok {
		if err := f.Forget(ctx, ScopeRun); err != nil {
			return fmt.Errorf("forget the saved values of the run: %w", err)
		}
		if err := f.Forget(ctx, ScopeStable); err != nil {
			return fmt.Errorf("forget the saved values of the upgrade: %w", err)
		}
	}
	return nil
}

func (p CleanParts) cleanReturned(ctx context.Context, env Env) error {
	var failed []error
	if err := p.cleanObjects(ctx, env, false); err != nil {
		failed = append(failed, fmt.Errorf("%s: %w", cleanObjects, err))
	}
	if err := p.dropFailed(ctx, env); err != nil {
		failed = append(failed, err)
	}
	if f, ok := env.Ledger.(Forgetter); ok && len(failed) == 0 {
		if err := f.Forget(ctx, ScopeRun); err != nil {
			failed = append(failed, fmt.Errorf("forget the saved values of the run: %w", err))
		}
	}
	return errors.Join(failed...)
}

// cleanObjects removes the objects. For a finished run the old names go first,
// then the objects of attempts that did not finish, and the state tables last:
// the abandoned prefixes are told apart from the live ones by those tables.
func (p CleanParts) cleanObjects(ctx context.Context, env Env, finished bool) error {
	if p.Objects == nil {
		return nil
	}
	prefixes, err := recordedPrefixes(ctx, env)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	if finished {
		if keep, err = p.Objects.LiveGUIDs(ctx); errors.Is(err, ErrStateGone) {
			env.Log.InfoContext(ctx, "clean-up: the state tables of the object copies are gone; the objects were cleaned before")
			return nil
		} else if err != nil {
			return fmt.Errorf("read the live project GUIDs: %w", err)
		}
		// A finished run with no live GUID at all, and prefixes recorded, is not a
		// state that a working upgrade leaves. Deleting every prefix would delete
		// the platform's data, so nothing is deleted.
		if len(keep) == 0 && len(prefixes) > 0 {
			return errors.New("no live project GUID is known, but prefixes were recorded; nothing is removed")
		}
		objects, err := p.Objects.RemoveOldNames(ctx)
		if err != nil {
			return err
		}
		env.Log.InfoContext(ctx, "clean-up: the objects under the old project numbers are removed", "objects", objects)
	}
	n, err := p.Objects.RemoveAbandoned(ctx, prefixes, keep)
	if err != nil {
		return err
	}
	if n > 0 {
		env.Log.InfoContext(ctx, "clean-up: the objects of attempts that did not finish are removed", "objects", n)
	}
	if finished {
		return p.Objects.DropState(ctx)
	}
	return nil
}

// StoredPrefixKind (scope stable) holds every project GUID that a stored-object
// pass has put objects under, as key "<project number>|<GUID>". The pass writes
// it before the first copy, and the clean-up reads it to find the objects of an
// attempt that never finished.
const StoredPrefixKind = "stored-prefix"

// recordedPrefixes are the project GUIDs that a stored-object pass has put
// objects under, from every attempt.
func recordedPrefixes(ctx context.Context, env Env) ([]string, error) {
	saved, err := env.Ledger.Saved(ctx, ScopeStable, StoredPrefixKind)
	if err != nil {
		return nil, fmt.Errorf("read the recorded prefixes: %w", err)
	}
	seen := map[string]bool{}
	var out []string
	for key := range saved {
		_, guid, ok := strings.Cut(key, "|")
		if ok && guid != "" && !seen[guid] {
			seen[guid] = true
			out = append(out, guid)
		}
	}
	return out, nil
}

func (p CleanParts) cleanVectors(ctx context.Context, env Env) error {
	if p.Vectors == nil {
		return nil
	}
	err := p.Vectors.RemoveNumberKeys(ctx)
	if errors.Is(err, ErrKeysKept) {
		env.Log.WarnContext(ctx, "clean-up: the numeric keys of the vector points stay", "why", err.Error())
		return nil
	}
	return err
}

func (p CleanParts) cleanCounters(ctx context.Context, env Env) error {
	if p.Counters == nil {
		return nil
	}
	n, err := p.Counters.RemoveOldCounters(ctx)
	if err != nil {
		return err
	}
	env.Log.InfoContext(ctx, "clean-up: the budget counters in the old form are removed", "counters", n)
	return nil
}

// failedSuffix is what follows "<name>_failed_" in the name of a copy that could
// not be dropped: the run id.
var failedSuffix = regexp.MustCompile(`^[0-9A-Za-z]{1,32}$`)

// dropFailed drops the copies that a return could not drop. They are found by
// name, so a copy of any earlier run goes too.
func (p CleanParts) dropFailed(ctx context.Context, env Env) error {
	if p.Databases == nil {
		return nil
	}
	var failed []error
	for _, d := range env.Run.Databases {
		prefix := d.Name + FailedInfix
		names, err := p.Databases.WithPrefix(ctx, prefix)
		if err != nil {
			failed = append(failed, fmt.Errorf("list the copies of failed runs of %s: %w", d.Name, err))
			continue
		}
		for _, name := range names {
			if !strings.HasPrefix(name, prefix) || !failedSuffix.MatchString(strings.TrimPrefix(name, prefix)) {
				continue // a name that this program did not make
			}
			if err := p.Databases.Drop(ctx, name); err != nil {
				failed = append(failed, fmt.Errorf("drop %s: %w", name, err))
				continue
			}
			env.Log.InfoContext(ctx, "clean-up: the copy of a failed run is dropped", "database", name)
		}
	}
	return errors.Join(failed...)
}

// dropOld drops <name>_pre_guid of each database, when the converted database
// stands under <name>.
func (p CleanParts) dropOld(ctx context.Context, env Env) error {
	if p.Databases == nil {
		return nil
	}
	for _, d := range env.Run.Databases {
		live, err := p.Databases.Exists(ctx, d.Name)
		if err != nil {
			return fmt.Errorf("look for %s: %w", d.Name, err)
		}
		if !live {
			return fmt.Errorf("the database %s does not exist, so %s is the only copy of the data and is not dropped", d.Name, d.PreName())
		}
	}
	for _, d := range env.Run.Databases {
		pre := d.PreName()
		there, err := p.Databases.Exists(ctx, pre)
		if err != nil {
			return fmt.Errorf("look for %s: %w", pre, err)
		}
		if !there {
			continue
		}
		if err := p.Databases.Drop(ctx, pre); err != nil {
			return fmt.Errorf("drop %s: %w", pre, err)
		}
		env.Log.InfoContext(ctx, "clean-up: the old database is dropped", "database", pre)
	}
	return nil
}

// Forgetter is a Ledger that can delete what it saved. The state store
// implements it; the clean-up uses it when it is done.
type Forgetter interface {
	// Forget deletes every value of the scope: for ScopeRun the values of the
	// run that the ledger works for, for ScopeStable the values kept across runs.
	Forget(ctx context.Context, scope Scope) error
}
