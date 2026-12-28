package upgrade

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// The proof of the fence: no writer exists, and a writer that only terminates is
// one. It is made once by Prove, and repeated by the watcher (watcher.go).

// ErrGuardBroken marks a database proof that READ the databases and found that
// an original accepts connections or has a session. DBCopier.ProveGuard wraps it
// for those findings only. Any other error of the proof (the admin connection
// failed, a query failed) means the proof could not be made, which the watcher
// tolerates a few times in a row, as it does for the platform API.
var ErrGuardBroken = errors.New("upgrade: an original database is not guarded")

// errWriter is a proof that found a writer.
type errWriter struct{ left string }

func (e errWriter) Error() string { return "a writer exists: " + e.left }

// Prove checks once that no writer exists. It does not wait.
func (f *fence) Prove(ctx context.Context, _ Env) error {
	left, err := f.p.alive(ctx)
	if err != nil {
		return fmt.Errorf("look for writers: %w", err)
	}
	if len(left) > 0 {
		return errWriter{left: describe(left, 5)}
	}
	return nil
}

// waitGone polls until nothing of the wave (or an earlier one) is alive. It
// asks for the stop again on every round: a controller may bring a workload
// back.
func (f *fence) waitGone(ctx context.Context, env Env, items []Item, wave Wave) error {
	var last []Alive
	for round := 0; ; round++ {
		left, err := f.p.alive(ctx)
		if err != nil {
			if ctx.Err() != nil && len(last) > 0 {
				// the time ended inside a call: say what was still there
				return fmt.Errorf("writers are still there (%s): %w", describe(last, 5), ctx.Err())
			}
			return fmt.Errorf("look for writers: %w", err)
		}
		left = upTo(left, wave)
		last = left
		if len(left) == 0 {
			return nil
		}
		if round > 0 && round%5 == 0 {
			env.Log.WarnContext(ctx, "writers are still there after the stop", "left", describe(left, 5))
		}
		if round > 0 {
			if err := f.stopAll(ctx, items); err != nil {
				env.Log.WarnContext(ctx, "stopping again failed", "err", err)
			}
		}
		if err := f.sleep(ctx, f.poll); err != nil {
			return fmt.Errorf("writers are still there (%s): %w", describe(left, 5), err)
		}
	}
}

// upTo keeps what a stop of the wave is answerable for.
func upTo(in []Alive, wave Wave) []Alive {
	var out []Alive
	for _, a := range in {
		if a.Wave <= wave {
			out = append(out, a)
		}
	}
	return out
}

func describe(left []Alive, max int) string {
	names := make([]string, 0, len(left))
	for _, a := range left {
		names = append(names, a.What)
	}
	sort.Strings(names)
	more := ""
	if len(names) > max {
		more = fmt.Sprintf(" and %d more", len(names)-max)
		names = names[:max]
	}
	return strings.Join(names, ", ") + more
}
