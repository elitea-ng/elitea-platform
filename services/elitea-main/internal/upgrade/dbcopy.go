package upgrade

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// kindCopyDone is the Ledger kind that says a copy is complete: the key is the
// name of the original and the value is the OID of the copy. A copy is reused
// only when this is saved and the OID still matches, so a copy of an earlier
// run, a copy that a kill cut before the replay of its settings, and a stray
// database of that name are all dropped and made again.
const kindCopyDone = "copydone"

// Copy makes <name>_guid_new from each original with CREATE DATABASE ...
// TEMPLATE and replays the ACL and the settings on it (B5). A complete copy of
// this run is kept; any other database of that name is dropped and made again.
func (c *PgCopier) Copy(ctx context.Context, env Env) error {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)
	done, err := env.Ledger.Saved(ctx, ScopeRun, kindCopyDone)
	if err != nil {
		return err
	}
	for _, d := range env.Run.Databases {
		rec, err := savedRecord(ctx, env, d)
		if err != nil {
			return err
		}
		if err := c.copyOne(ctx, env, conn, d, rec, done[d.Name]); err != nil {
			return err
		}
	}
	return nil
}

func (c *PgCopier) copyOne(ctx context.Context, env Env, conn *pgx.Conn, d Database, rec aclRecord, doneOID []byte) error {
	log := env.Log.With("database", d.Name, "copy", d.CopyName())
	orig, exists, err := info(ctx, conn, d.Name)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("the database %q does not exist: nothing to copy", d.Name)
	}
	if orig.AllowConn {
		return fmt.Errorf("the database %q accepts connections: it is copied only behind the guard", d.Name)
	}
	cp, copyExists, err := info(ctx, conn, d.CopyName())
	if err != nil {
		return err
	}
	if copyExists && string(doneOID) == strconv.FormatUint(uint64(cp.OID), 10) {
		log.Info("the copy of this run is complete; it is kept")
		return nil
	}
	if copyExists {
		log.Warn("a database with the name of the copy exists but is not a complete copy of this run; it is dropped and made again")
	}
	// A statement of an earlier instance can still run on the server after that
	// instance was killed: the server does not see the closed socket until the
	// statement ends. Wait for it, or the second CREATE would meet the first.
	if err := c.waitForCreate(ctx, conn, d.CopyName()); err != nil {
		return err
	}
	if _, copyExists, err = info(ctx, conn, d.CopyName()); err != nil {
		return err
	} else if copyExists {
		if err := dropDatabase(ctx, conn, d.CopyName()); err != nil {
			return err
		}
	}
	start := time.Now()
	if err := createFrom(ctx, conn, d.CopyName(), d.Name, rec.Owner, rec.Tablespace); err != nil {
		return err
	}
	if err := replay(ctx, conn, d.CopyName(), rec); err != nil {
		return err
	}
	cp, _, err = info(ctx, conn, d.CopyName())
	if err != nil {
		return err
	}
	// Complete only now: the copy exists and carries its ACL and its settings.
	if _, err := env.Ledger.SaveOnce(ctx, ScopeRun, kindCopyDone, d.Name, []byte(strconv.FormatUint(uint64(cp.OID), 10))); err != nil {
		return fmt.Errorf("record the copy of database %q: %w", d.Name, err)
	}
	log.Info("the copy is complete", "seconds", int(time.Since(start).Seconds()))
	return nil
}

// waitForCreate waits while a CREATE DATABASE of the admin role that makes the
// named copy runs on the server. A statement that makes another database (of
// another deployment that shares the server) is not ours and is not waited for.
func (c *PgCopier) waitForCreate(ctx context.Context, conn *pgx.Conn, copyName string) error {
	for {
		n, err := runningCreates(ctx, conn, []string{copyName}, false)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if err := c.sleep(ctx); err != nil {
			return fmt.Errorf("a CREATE DATABASE of an earlier instance is still running: %w", err)
		}
	}
}

// cancelCreates cancels every CREATE DATABASE of the admin role that makes one
// of the copies, and waits until each is gone. A killed or timed-out instance
// leaves its statement running on the server: the server does not see the closed
// socket until the statement ends. While it runs the original is the template,
// and PostgreSQL holds new connections to it, so the old servers would wait for
// the end of the copy (hours) instead of starting in seconds.
func (c *PgCopier) cancelCreates(ctx context.Context, conn *pgx.Conn, copyNames []string) error {
	for {
		n, err := runningCreates(ctx, conn, copyNames, true)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if err := c.sleep(ctx); err != nil {
			return fmt.Errorf("a CREATE DATABASE of an earlier instance cannot be stopped: %w", err)
		}
	}
}

func (c *PgCopier) sleep(ctx context.Context) error {
	poll := c.Poll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(poll):
		return nil
	}
}

// runningCreates counts the CREATE DATABASE statements of the admin role that
// name one of the copies, and cancels them when cancel is set.
func runningCreates(ctx context.Context, conn *pgx.Conn, copyNames []string, cancel bool) (int, error) {
	quoted := make([]string, len(copyNames))
	for i, n := range copyNames {
		quoted[i] = ident(n)
	}
	var n int
	// The statement text is what createFrom wrote, with the copy name quoted.
	err := conn.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE CASE WHEN $2 THEN pg_cancel_backend(pid) ELSE true END)
  FROM pg_stat_activity
 WHERE pid <> pg_backend_pid() AND usename = current_user AND backend_type = 'client backend'
   AND state = 'active' AND query ILIKE 'CREATE DATABASE%'
   AND EXISTS (SELECT 1 FROM unnest($1::text[]) AS q WHERE strpos(query, q) > 0)`, quoted, cancel).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("look for a running CREATE DATABASE: %w", err)
	}
	return n, nil
}

// DropCopies drops the copies. A copy that cannot be dropped is renamed
// <name>_failed_<run id> for the cleanup (the return, step 5). It acts only
// while the names are unchanged: after a rename the copy is the database that
// holds the platform.
func (c *PgCopier) DropCopies(ctx context.Context, env Env) error {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)
	if err := c.requireNamesUnchanged(ctx, conn, env, "drop the copies"); err != nil {
		return err
	}
	for _, d := range env.Run.Databases {
		_, exists, err := info(ctx, conn, d.CopyName())
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		// Nobody may connect to a copy that is going away.
		if err := setAllow(ctx, conn, d.CopyName(), false); err != nil {
			return err
		}
		dropErr := dropDatabase(ctx, conn, d.CopyName())
		if dropErr == nil {
			env.Log.Info("the copy is dropped", "copy", d.CopyName())
			continue
		}
		failed := d.FailedName(shortRunID(env.Run.ID))
		if _, taken, err := info(ctx, conn, failed); err != nil {
			return err
		} else if taken {
			if err := dropDatabase(ctx, conn, failed); err != nil {
				return fmt.Errorf("the copy %q cannot be dropped and the name %q is taken: %w", d.CopyName(), failed, dropErr)
			}
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s RENAME TO %s", ident(d.CopyName()), ident(failed))); err != nil {
			return fmt.Errorf("the copy %q cannot be dropped (%v) and cannot be renamed: %w", d.CopyName(), dropErr, err)
		}
		env.Log.Warn("the copy could not be dropped; it is renamed for the cleanup", "copy", d.CopyName(), "renamed", failed, "err", dropErr)
	}
	return nil
}

// requireNamesUnchanged refuses an act that is only right while every original
// has its own name (the return). Without a recorded intent no rename was
// started, so a stale <name>_pre_guid of an earlier upgrade does not matter
// here: A1 refuses it before anything is changed.
func (c *PgCopier) requireNamesUnchanged(ctx context.Context, conn *pgx.Conn, env Env, what string) error {
	for _, d := range env.Run.Databases {
		n, err := namesOf(ctx, conn, d)
		if err != nil {
			return err
		}
		unchanged := n.Original && (!n.Pre || env.Run.Intent == nil)
		if !unchanged {
			return fmt.Errorf("cannot %s: database %q has its name moved (original %t, old name %t, copy %t); a name that was swapped belongs to the converted database",
				what, d.Name, n.Original, n.Pre, n.Copy)
		}
	}
	return nil
}
