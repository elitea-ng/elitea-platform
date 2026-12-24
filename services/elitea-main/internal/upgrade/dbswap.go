package upgrade

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// swapPlans decides, by PlanSwap, the next renames of every database. The
// intent is "recorded" when the run holds it; the swap is "published" when the
// run says so.
func swapPlans(ctx context.Context, conn *pgx.Conn, env Env) (map[string]SwapPlan, error) {
	plans := make(map[string]SwapPlan, len(env.Run.Databases))
	for _, d := range env.Run.Databases {
		names, err := namesOf(ctx, conn, d)
		if err != nil {
			return nil, err
		}
		plan, err := PlanSwap(d, names, env.Run.Intent != nil, !env.Run.Swapped.IsZero())
		if err != nil {
			return nil, err
		}
		plans[d.Name] = plan
	}
	return plans, nil
}

func (c *PgCopier) swapState(ctx context.Context, conn *pgx.Conn, env Env) (SwapState, error) {
	plans, err := swapPlans(ctx, conn, env)
	if err != nil {
		return 0, err
	}
	states := make([]SwapState, 0, len(plans))
	for _, d := range env.Run.Databases {
		states = append(states, plans[d.Name].State)
	}
	return FoldSwapStates(states), nil
}

// SwapState says what the names look like now: not started when every original
// has its name, done when every copy has taken it, partial in between. The
// state of all the databases is one state, so that a kill after the first
// database and before the last is never read as a finished swap.
func (c *PgCopier) SwapState(ctx context.Context, env Env) (SwapState, error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer closeConn(ctx, conn)
	return c.swapState(ctx, conn, env)
}

// Swap renames the originals to <name>_pre_guid and the copies to <name>, in the
// order of the recorded intent, and opens the new databases as its last act
// (B7). It decides every rename by PlanSwap and nothing else, so it can be
// called again after a kill or an error: it does the renames that are left.
func (c *PgCopier) Swap(ctx context.Context, env Env) error {
	if env.Run.Intent == nil {
		return errors.New("the swap needs a recorded intent: it is written before the first rename")
	}
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)
	byName := map[string]Database{}
	for _, d := range env.Run.Databases {
		byName[d.Name] = d
	}
	done := 0
	for _, name := range env.Run.Intent.Order {
		d, ok := byName[name]
		if !ok {
			return fmt.Errorf("the swap intent names database %q, which is not in the run", name)
		}
		names, err := namesOf(ctx, conn, d)
		if err != nil {
			return err
		}
		plan, err := PlanSwap(d, names, true, !env.Run.Swapped.IsZero())
		if err != nil {
			return err
		}
		switch plan.Action {
		case SwapNothing:
			continue
		case SwapCopyFirst:
			return fmt.Errorf("the copy %q is missing: it must exist before the swap", d.CopyName())
		}
		for _, r := range plan.Renames {
			// A rename needs a database without a session. Nothing may connect to
			// the copy from now on: it leaves its name for the final one.
			if r.From == d.CopyName() {
				if err := setAllow(ctx, conn, r.From, false); err != nil {
					return err
				}
				if err := c.endSessions(ctx, conn, r.From); err != nil {
					return err
				}
			}
			if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s RENAME TO %s", ident(r.From), ident(r.To))); err != nil {
				return fmt.Errorf("rename database %q to %q: %w", r.From, r.To, err)
			}
			done++
			env.Log.Info("database renamed", "from", r.From, "to", r.To)
			if c.AfterRename != nil {
				c.AfterRename(done)
			}
		}
		if plan.Action == SwapReverse {
			return fmt.Errorf("the copy of %q is gone, so the original has its name back: the swap cannot go on", d.Name)
		}
	}
	// The last act: the new databases accept connections. The original of each
	// keeps ALLOW_CONNECTIONS false under its old name. The main database is
	// the last, because the servers need it first.
	for _, name := range env.Run.Intent.Order {
		if err := setAllow(ctx, conn, name, true); err != nil {
			return err
		}
	}
	return nil
}
