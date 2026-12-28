package upgrade

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PgCopier is the DBCopier on PostgreSQL (work package 3). It copies each
// database with CREATE DATABASE ... TEMPLATE, guards the originals with
// ALLOW_CONNECTIONS false, swaps the names by PlanSwap and takes the platform
// back to the originals.
//
// Every call opens one short connection with the admin DSN to the control
// database, which is neither an original nor a copy. CREATE DATABASE ...
// TEMPLATE and ALTER DATABASE ... RENAME fail while any session sits on the
// source, so the job's own connection must not be on one. No message holds the
// DSN.
type PgCopier struct {
	adminDSN string
	control  string

	// SessionWait is how long Guard waits for the sessions of a database to end
	// (default 60 s).
	SessionWait time.Duration
	// Poll is the wait between two looks at pg_stat_activity (default 250 ms).
	Poll time.Duration
	// AfterRename runs after the n-th rename of a swap. It is for tests that kill
	// the swap half way. It is never set in production.
	AfterRename func(n int)
}

// NewPgCopierIn makes a copier that sits on the control database: the state
// database of the deployment (StateDatabaseFor).
func NewPgCopierIn(adminDSN, control string) *PgCopier {
	return &PgCopier{adminDSN: adminDSN, control: control, SessionWait: 60 * time.Second, Poll: 250 * time.Millisecond}
}

const upgradeApplicationName = "elitea-upgrade"

// connect opens the job's connection. It is on the control database.
func (c *PgCopier) connect(ctx context.Context) (*pgx.Conn, error) {
	return c.connectTo(ctx, c.control)
}

// connectTo opens a connection to a named database with the admin DSN.
func (c *PgCopier) connectTo(ctx context.Context, database string) (*pgx.Conn, error) {
	if c.adminDSN == "" {
		return nil, errNoAdminDSN
	}
	cfg, err := pgx.ParseConfig(c.adminDSN)
	if err != nil {
		// The cause of a parse error can hold the DSN, so it is not wrapped.
		return nil, fmt.Errorf("%w: the admin DSN is not a valid PostgreSQL URL", ErrUsage)
	}
	cfg.Database = database
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = upgradeApplicationName
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to database %q with the admin DSN: %w", database, err)
	}
	return conn, nil
}

func closeConn(ctx context.Context, conn *pgx.Conn) {
	if conn != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
	}
}

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

// dbInfo is what pg_database says about one database.
type dbInfo struct {
	OID       uint32
	Owner     string
	AllowConn bool
}

// info reads a database. exists is false when there is none by that name.
func info(ctx context.Context, conn *pgx.Conn, name string) (i dbInfo, exists bool, err error) {
	err = conn.QueryRow(ctx,
		`SELECT oid, pg_get_userbyid(datdba), datallowconn FROM pg_database WHERE datname = $1`, name).
		Scan(&i.OID, &i.Owner, &i.AllowConn)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbInfo{}, false, nil
	}
	if err != nil {
		return dbInfo{}, false, fmt.Errorf("read database %q: %w", name, err)
	}
	return i, true, nil
}

// namesOf says which of the three names of d exist.
func namesOf(ctx context.Context, conn *pgx.Conn, d Database) (Names, error) {
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname = ANY($1)`,
		[]string{d.Name, d.PreName(), d.CopyName()})
	if err != nil {
		return Names{}, fmt.Errorf("read the names of database %q: %w", d.Name, err)
	}
	defer rows.Close()
	var n Names
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return Names{}, err
		}
		switch name {
		case d.Name:
			n.Original = true
		case d.PreName():
			n.Pre = true
		case d.CopyName():
			n.Copy = true
		}
	}
	return n, rows.Err()
}

// FoldSwapStates folds the state of every database into one. Only "all not started"
// and "all done" are those states; anything between is partial, so that a kill
// after the first database and before the last is never read as a finished
// swap.
func FoldSwapStates(states []SwapState) SwapState {
	if len(states) == 0 {
		return SwapNotStarted
	}
	notStarted, done := true, true
	for _, s := range states {
		if s != SwapNotStarted {
			notStarted = false
		}
		if s != SwapDone {
			done = false
		}
	}
	switch {
	case notStarted:
		return SwapNotStarted
	case done:
		return SwapDone
	}
	return SwapPartial
}

// serverVersionNum is server_version_num: 150000 is PostgreSQL 15.
func serverVersionNum(ctx context.Context, conn *pgx.Conn) (int, error) {
	var v string
	if err := conn.QueryRow(ctx, `SHOW server_version_num`).Scan(&v); err != nil {
		return 0, fmt.Errorf("read the server version: %w", err)
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("read the server version: %q is not a number", v)
	}
	return n, nil
}

// createFrom is CREATE DATABASE <name> TEMPLATE <template> ... . FILE_COPY keeps
// the WAL small (PostgreSQL 15 and later); an older server uses its only way.
func createFrom(ctx context.Context, conn *pgx.Conn, name, template, owner, tablespace string) error {
	version, err := serverVersionNum(ctx, conn)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE DATABASE %s TEMPLATE %s OWNER %s", ident(name), ident(template), ident(owner))
	if tablespace != "" && tablespace != "pg_default" {
		fmt.Fprintf(&b, " TABLESPACE %s", ident(tablespace))
	}
	if version >= 150000 {
		b.WriteString(" STRATEGY FILE_COPY")
	}
	if _, err := conn.Exec(ctx, b.String()); err != nil {
		return explainCreate(name, template, err)
	}
	return nil
}

// explainCreate says what a failed CREATE DATABASE means for an operator.
func explainCreate(name, template string, err error) error {
	switch {
	case isCode(err, "42501"): // insufficient_privilege
		return Refusef("the admin role may not create database %q from %q: it needs CREATEDB and membership in the role that owns %q", name, template, template)
	case isCode(err, "55006"): // object_in_use
		return fmt.Errorf("database %q is in use, so it cannot be the template of %q: %w", template, name, err)
	case isCode(err, "53100"), isCode(err, "53200"): // disk_full, out_of_memory
		return fmt.Errorf("the server has no room to create database %q (disk full): %w", name, err)
	}
	return fmt.Errorf("create database %q from %q: %w", name, template, err)
}

// dropDatabase drops a database and ends the sessions on it (PostgreSQL 13+).
//
// FORCE is refused when the admin role may not end one of the processes on the
// database, and the autovacuum of the server is such a process: it can come to
// a new database at any moment. The plain form ends an autovacuum itself and
// waits up to five seconds for the other sessions. When it does not succeed
// either, the first refusal is the one that says what is wrong.
func dropDatabase(ctx context.Context, conn *pgx.Conn, name string) error {
	statement := "DROP DATABASE IF EXISTS " + ident(name)
	_, err := conn.Exec(ctx, statement+" WITH (FORCE)")
	if isCode(err, "42501") { // insufficient_privilege
		if _, plain := conn.Exec(ctx, statement); plain == nil {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("drop database %q: %w", name, err)
	}
	return nil
}

// shortRunID is the part of a run id that goes into a database name.
func shortRunID(id string) string {
	if len(id) > runIDNameBytes {
		return id[:runIDNameBytes]
	}
	return id
}

// runIDNameBytes is how much of a run id goes into a database name (a run id
// is 12 hexadecimal digits; Database.Validate counts the same).
const runIDNameBytes = 12

// Compile-time check.
var _ DBCopier = (*PgCopier)(nil)
