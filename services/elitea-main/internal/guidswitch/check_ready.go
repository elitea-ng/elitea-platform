package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Uncovered returns the findings of columns that no step in the given lists
// converts. The check calls a column "deferred" when the core does not convert
// it; a step of the confirmed run (the digests, the counters, the legal holds,
// the agent-state sessions) usually does. Only the columns that no step takes
// stop a confirmed run, so only they stop the check. The lists are the ones the
// confirmed run passes as Options.Before and Options.After.
func Uncovered(deferred []Finding, steps ...[]Step) []Finding {
	covered := map[string]bool{}
	for _, list := range steps {
		for _, step := range list {
			if c, ok := step.(Converter); ok {
				for _, key := range c.Converts() {
					covered[key] = true
				}
			}
		}
	}
	var left []Finding
	for _, f := range deferred {
		if !covered[f.Column] {
			left = append(left, f)
		}
	}
	return left
}

// ReleaseGuardOff reports whether the guard trigger of the releases is disabled.
// The run lifts it for the conversion and puts it back at its end, so a
// database where it is off was stopped in the middle of a run, or someone
// lifted it by hand. It is false when the table does not exist.
func ReleaseGuardOff(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var off bool
	err := pool.QueryRow(ctx, `SELECT COALESCE(bool_or(t.tgenabled = 'D'), false)
FROM pg_trigger AS t
WHERE t.tgrelid = to_regclass($1) AND t.tgname = $2 AND NOT t.tgisinternal`, releasesTable, releaseGuardTrigger).Scan(&off)
	if err != nil {
		return false, fmt.Errorf("guidswitch: read the guard of the releases: %w", err)
	}
	return off, nil
}
