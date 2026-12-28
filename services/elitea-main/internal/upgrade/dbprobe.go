package upgrade

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// probePrefix names the scratch databases of the probe. A probe that was killed
// leaves some behind; the next probe drops them (it holds the run lock, so no
// other probe runs).
const probePrefix = "elitea_upg_probe_"

// Probe makes a scratch database owned by the owner of the main database,
// makes a second one from it with TEMPLATE, sets ALLOW_CONNECTIONS on it, ends
// a session on it, replays an ACL and a setting on the copy, renames both and
// drops both. It tests every database right that the window needs on the real
// server, whatever managed service it is, and changes nothing that matters
// (A1a). It also refuses a stale <name>_pre_guid of an earlier upgrade, which
// the swap could not tell from its own.
func (c *PgCopier) Probe(ctx context.Context, env Env) (err error) {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer closeConn(ctx, conn)

	// Names that are in the way come first: they need no right to find.
	for _, d := range env.Run.Databases {
		names, err := namesOf(ctx, conn, d)
		if err != nil {
			return err
		}
		if !names.Original {
			return fmt.Errorf("the database %q does not exist", d.Name)
		}
		if _, err := PlanSwap(d, names, env.Run.Intent != nil, false); err != nil {
			return err
		}
	}
	if err := c.checkSignalRights(ctx, conn, env.Run.Databases); err != nil {
		return err
	}
	main, ok := env.Run.Main()
	if !ok {
		return fmt.Errorf("%w: the run has no main database", ErrUsage)
	}
	rec, err := readRecord(ctx, conn, main.Name)
	if err != nil {
		return err
	}
	if err := c.dropLeftovers(ctx, conn); err != nil {
		return err
	}

	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	base := probePrefix + hex.EncodeToString(suffix[:])
	one, pre, two := base, base+PreSuffix, base+CopySuffix
	defer func() {
		// Whatever happened, the scratch databases go.
		clean := context.WithoutCancel(ctx)
		cleanCtx, cancel := context.WithTimeout(clean, 30*time.Second)
		defer cancel()
		for _, n := range []string{one, pre, two} {
			if derr := dropDatabase(cleanCtx, conn, n); derr != nil && err == nil {
				err = derr
			}
		}
	}()

	if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s TEMPLATE template0 OWNER %s", ident(one), ident(rec.Owner))); err != nil {
		return explainProbe("create a database owned by "+rec.Owner, err)
	}
	// A session on it, to prove that the admin role can end it.
	session, err := c.connectTo(ctx, one)
	if err != nil {
		return fmt.Errorf("connect to the scratch database: %w", err)
	}
	defer closeConn(ctx, session)
	if _, err := conn.Exec(ctx, fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", ident(one))); err != nil {
		return explainProbe("revoke an ACL entry", err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s SET lock_timeout TO '0'", ident(one))); err != nil {
		return explainProbe("set a database setting", err)
	}
	if rec.hasRoleSettings() {
		if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER ROLE %s IN DATABASE %s SET lock_timeout TO '0'", ident(rec.Owner), ident(one))); err != nil {
			return explainProbe("set a role setting in a database (the original has role settings, which the copy must carry)", err)
		}
	}
	if err := setAllow(ctx, conn, one, false); err != nil {
		return explainProbe("set ALLOW_CONNECTIONS false", err)
	}
	if err := c.endSessions(ctx, conn, one); err != nil {
		return err
	}
	scratch, err := readRecord(ctx, conn, one)
	if err != nil {
		return err
	}
	if err := createFrom(ctx, conn, two, one, scratch.Owner, scratch.Tablespace); err != nil {
		return err
	}
	if err := replay(ctx, conn, two, scratch); err != nil {
		return explainProbe("replay the ACL and the settings on a copy", err)
	}
	got, err := readRecord(ctx, conn, two)
	if err != nil {
		return err
	}
	if len(got.ACL) != len(scratch.ACL) || len(got.Settings) != len(scratch.Settings) {
		return fmt.Errorf("a copy does not carry the ACL and the settings of its source on this server: source has %d entries and %d settings, copy has %d and %d",
			len(scratch.ACL), len(scratch.Settings), len(got.ACL), len(got.Settings))
	}
	for _, r := range []struct{ from, to string }{{one, pre}, {two, one}} {
		if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s RENAME TO %s", ident(r.from), ident(r.to))); err != nil {
			return explainProbe("rename a database", err)
		}
	}
	if err := setAllow(ctx, conn, one, true); err != nil {
		return explainProbe("set ALLOW_CONNECTIONS true", err)
	}
	return nil
}

// explainProbe says which right is missing. A permission error is a refusal: it
// is found before anything is fenced, and no retry helps.
func explainProbe(what string, err error) error {
	if isCode(err, "42501") {
		return Refusef("the admin role may not %s: %v", what, err)
	}
	return fmt.Errorf("cannot %s on this server: %w", what, err)
}

// dropLeftovers drops the scratch databases of a probe that was killed.
func (c *PgCopier) dropLeftovers(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE left(datname, $1) = $2`, len(probePrefix), probePrefix)
	if err != nil {
		return fmt.Errorf("look for scratch databases: %w", err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, n := range names {
		if !strings.HasPrefix(n, probePrefix) {
			continue
		}
		if err := dropDatabase(ctx, conn, n); err != nil {
			return err
		}
	}
	return nil
}

// checkSignalRights looks at the roles that hold a session on an original now,
// while the old servers still run, and refuses when the admin role could not end
// one of them. Found here it costs no outage; found by the guard it would be a
// return after the writers were stopped.
//
// A session of a superuser can only be ended by a superuser. Any other session
// can be ended by a superuser, by a member of pg_signal_backend, and by a member
// of the role of the session.
func (c *PgCopier) checkSignalRights(ctx context.Context, conn *pgx.Conn, dbs []Database) error {
	names := make([]string, 0, len(dbs))
	for _, d := range dbs {
		names = append(names, d.Name)
	}
	rows, err := conn.Query(ctx, `
SELECT DISTINCT a.usename::text FROM pg_stat_activity AS a
 WHERE a.datname = ANY($1) AND a.pid <> pg_backend_pid() AND a.usename IS NOT NULL AND a.usename <> current_user
   AND `+clientSession+`
 ORDER BY 1`, names)
	if err != nil {
		return fmt.Errorf("look at the sessions on the originals: %w", err)
	}
	var roles []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			rows.Close()
			return err
		}
		roles = append(roles, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var stuck []string
	for _, role := range roles {
		var can bool
		err := conn.QueryRow(ctx, `
SELECT (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)
    OR (NOT target.rolsuper AND (pg_has_role(current_user, 'pg_signal_backend', 'MEMBER') OR pg_has_role(current_user, target.oid, 'MEMBER')))
  FROM pg_roles AS target WHERE target.rolname = $1`, role).Scan(&can)
		if err != nil {
			return fmt.Errorf("check the right to end the sessions of role %q: %w", role, err)
		}
		if !can {
			stuck = append(stuck, role)
		}
	}
	if len(stuck) > 0 {
		return Refusef("the admin role cannot end the sessions of these roles, which hold sessions on the databases now: %s. Grant it pg_signal_backend (a role that is a superuser needs a superuser admin)", strings.Join(stuck, ", "))
	}
	return nil
}
