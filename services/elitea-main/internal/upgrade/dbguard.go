package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The guard is the backstop of the fence for the database only. Once the
// writers are proven stopped, each original gets ALLOW_CONNECTIONS false. That
// refuses every connection, a superuser's too, and it is a setting of the
// database, so it holds whatever pod, container or process tries to connect.
// S3, NATS and Qdrant have no such guard, which is why the watcher exists.

// Guard records the ACL and the settings of each original through the Ledger,
// sets ALLOW_CONNECTIONS false on it, and ends every session on it.
func (c *PgCopier) Guard(ctx context.Context, env Env) error {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)
	// Record, then act: everything that will be changed is saved first, and a
	// value that is saved is never replaced by a live read.
	for _, d := range env.Run.Databases {
		_, exists, err := info(ctx, conn, d.Name)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("the database %q does not exist: nothing to guard", d.Name)
		}
		rec, err := readRecord(ctx, conn, d.Name)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := env.Ledger.SaveOnce(ctx, ScopeRun, kindACL, d.Name, raw); err != nil {
			return fmt.Errorf("save the settings of database %q: %w", d.Name, err)
		}
	}
	for _, d := range env.Run.Databases {
		if err := setAllow(ctx, conn, d.Name, false); err != nil {
			return err
		}
	}
	for _, d := range env.Run.Databases {
		if err := c.endSessions(ctx, conn, d.Name); err != nil {
			return err
		}
	}
	return nil
}

// ProveGuard checks that each original refuses connections and has no session.
// It does not wait.
func (c *PgCopier) ProveGuard(ctx context.Context, env Env) error {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)
	for _, d := range env.Run.Databases {
		i, exists, err := info(ctx, conn, d.Name)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w: the database %q does not exist", ErrGuardBroken, d.Name)
		}
		if i.AllowConn {
			return fmt.Errorf("%w: the database %q accepts connections", ErrGuardBroken, d.Name)
		}
		n, err := sessionCount(ctx, conn, d.Name)
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: the database %q has %d sessions", ErrGuardBroken, d.Name, n)
		}
	}
	return nil
}

func setAllow(ctx context.Context, conn *pgx.Conn, name string, allow bool) error {
	if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s WITH ALLOW_CONNECTIONS %t", ident(name), allow)); err != nil {
		return fmt.Errorf("set ALLOW_CONNECTIONS %t on database %q: %w", allow, name, err)
	}
	return nil
}

// clientSession is the condition of a session of a client. A role that may not
// read the activity of other roles sees their sessions with a NULL backend_type
// (and a NULL state), so "client backend" alone would hide exactly the sessions
// of the app role, and the proof would pass with an old server still connected.
// A worker of the server (autovacuum, the apply worker of a replication) shows
// no role in that case, a session shows one.
const clientSession = "(backend_type = 'client backend' OR (backend_type IS NULL AND usename IS NOT NULL))"

// sessionCount counts the client sessions on a database, the job's own aside.
func sessionCount(ctx context.Context, conn *pgx.Conn, name string) (int, error) {
	var n int
	err := conn.QueryRow(ctx, `
SELECT count(*) FROM pg_stat_activity
 WHERE datname = $1 AND pid <> pg_backend_pid() AND `+clientSession, name).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count the sessions on database %q: %w", name, err)
	}
	return n, nil
}

// endSessions ends every session on the database and waits until none is left.
// A new one cannot come in while ALLOW_CONNECTIONS is false.
func (c *PgCopier) endSessions(ctx context.Context, conn *pgx.Conn, name string) error {
	wait, poll := c.SessionWait, c.Poll
	if wait <= 0 {
		wait = 60 * time.Second
	}
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	deadline := time.Now().Add(wait)
	for {
		_, err := conn.Exec(ctx, `
SELECT pg_terminate_backend(pid) FROM pg_stat_activity
 WHERE datname = $1 AND pid <> pg_backend_pid() AND `+clientSession, name)
		if isCode(err, "42501") { // insufficient_privilege
			return Refusef("the admin role may not end the sessions of other roles on database %q: grant it pg_signal_backend (or use a role that is a member of the app role)", name)
		}
		if err != nil {
			return fmt.Errorf("end the sessions on database %q: %w", name, err)
		}
		n, err := sessionCount(ctx, conn, name)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%d sessions are left on database %q: %w", n, name, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d sessions are left on database %q after %s", n, name, wait)
		}
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
	}
}

// Allow sets ALLOW_CONNECTIONS true on the originals (the return, step 1). It
// is only allowed while the names are unchanged: after a rename the name of the
// original belongs to the copy, and opening it would start old servers on a
// converted database.
func (c *PgCopier) Allow(ctx context.Context, env Env) error {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)
	if err := c.requireNamesUnchanged(ctx, conn, env, "open the originals again"); err != nil {
		return err
	}
	// A copy that is still being made holds the original as its template, and
	// connections to it wait until it ends. Stop it first.
	copies := make([]string, 0, len(env.Run.Databases))
	for _, d := range env.Run.Databases {
		copies = append(copies, d.CopyName())
	}
	if err := c.cancelCreates(ctx, conn, copies); err != nil {
		return err
	}
	for _, d := range env.Run.Databases {
		if _, exists, err := info(ctx, conn, d.Name); err != nil {
			return err
		} else if !exists {
			return fmt.Errorf("the database %q does not exist: it cannot accept connections again", d.Name)
		}
		if err := setAllow(ctx, conn, d.Name, true); err != nil {
			return err
		}
	}
	return nil
}
