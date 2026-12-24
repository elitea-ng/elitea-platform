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
	if err := c.waitForCreate(ctx, conn); err != nil {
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

// waitForCreate waits while a CREATE DATABASE of the admin role runs on the
// server.
func (c *PgCopier) waitForCreate(ctx context.Context, conn *pgx.Conn) error {
	poll := c.Poll
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	for {
		var n int
		err := conn.QueryRow(ctx, `
SELECT count(*) FROM pg_stat_activity
 WHERE pid <> pg_backend_pid() AND usename = current_user AND backend_type = 'client backend'
   AND state = 'active' AND query ILIKE 'CREATE DATABASE%'`).Scan(&n)
		if err != nil {
			return fmt.Errorf("look for a running CREATE DATABASE: %w", err)
		}
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("a CREATE DATABASE of an earlier instance is still running: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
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
