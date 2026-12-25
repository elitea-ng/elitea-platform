package legacypgvector

// The old number of a project, read from the table the upgrade leaves, against a
// real PostgreSQL: a project with a row, a project with none, a database with no
// table (a fresh install), a role that may not read it, and the drop that is
// asked for by GUID.

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestNumbersReadsTheOldNumberOfAProjectAndRefusesWhatItMayNotRead(t *testing.T) {
	root := superuserURL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	suffix := strconv.FormatInt(randomID(), 10)
	scratch := "legacy_numbers_" + suffix
	reader := "legacy_numbers_reader_" + suffix
	exec(ctx, t, root, "CREATE DATABASE "+pgx.Identifier{scratch}.Sanitize(), "CREATE ROLE "+pgx.Identifier{reader}.Sanitize()+" LOGIN PASSWORD 'pw'")
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		conn, err := pgx.Connect(cleanupCtx, root)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		_, _ = conn.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{scratch}.Sanitize()+" WITH (FORCE)")
		_, _ = conn.Exec(cleanupCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{reader}.Sanitize())
	})
	owner := inDatabase(t, root, scratch, "")
	readerURL := inDatabase(t, root, scratch, reader)

	connect := func(dsn string) *pgx.Conn {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	ownerConn, readerConn := connect(owner), connect(readerURL)

	// A fresh install has no table: no project had a number.
	project := objectids.ProjectIDFromTestNumber(7)
	if number, found, err := NewNumbers(ownerConn).Number(ctx, project); err != nil || found || number != 0 {
		t.Fatalf("no table: Number = %d, %v, %v; want none", number, found, err)
	}

	exec(ctx, t, owner,
		"CREATE SCHEMA elitea_audit",
		"CREATE TABLE elitea_audit.guid_number_map (kind text NOT NULL, old_project_number bigint NOT NULL, old_number bigint NOT NULL, guid uuid NOT NULL, PRIMARY KEY (kind, old_project_number, old_number))",
		"INSERT INTO elitea_audit.guid_number_map VALUES ('project', 42, 42, '"+project.String()+"'), ('agent', 42, 42, '"+objectids.ApplicationIDFromTestNumber(8).String()+"')",
		"GRANT USAGE ON SCHEMA elitea_audit TO "+pgx.Identifier{reader}.Sanitize(),
	)
	numbers := NewNumbers(ownerConn)
	number, found, err := numbers.Number(ctx, project)
	if err != nil || !found || number != 42 {
		t.Fatalf("Number = %d, %v, %v; want 42", number, found, err)
	}
	if _, found, err := numbers.Number(ctx, objectids.ProjectIDFromTestNumber(9)); err != nil || found {
		t.Fatalf("a project with no row: found = %v, err = %v; want none", found, err)
	}
	// The row of an agent with the same number is not a project.
	if got, found, err := numbers.Project(ctx, 42); err != nil || !found || got != project {
		t.Fatalf("Project(42) = %s, %v, %v; want %s", got, found, err, project)
	}
	if _, found, err := numbers.Project(ctx, 43); err != nil || found {
		t.Fatalf("Project(43): found = %v, err = %v; want none", found, err)
	}

	// A role that may not read the table is an error, not "no database": the data
	// of the project would stay while the step reads as finished.
	if _, _, err := NewNumbers(readerConn).Number(ctx, project); !errors.Is(err, ErrNumbersUnreadable) {
		t.Fatalf("a role without the right: err = %v, want ErrNumbersUnreadable", err)
	}
	exec(ctx, t, owner, "GRANT SELECT ON elitea_audit.guid_number_map TO "+pgx.Identifier{reader}.Sanitize())
	if number, found, err := NewNumbers(readerConn).Number(ctx, project); err != nil || !found || number != 42 {
		t.Fatalf("a role with the right: Number = %d, %v, %v; want 42", number, found, err)
	}
}

func TestDropByGUIDNeedsTheNumberReader(t *testing.T) {
	dropper := &Dropper{}
	if _, err := dropper.DropProjectDatabase(context.Background(), objectids.ProjectIDFromTestNumber(1)); err == nil {
		t.Fatal("a dropper without the reader of numbers must refuse, not report the step as done")
	}
}

// inDatabase gives the URL of the scratch database, as the superuser (role "")
// or as a role whose password is pw.
func inDatabase(t *testing.T, root, database, role string) string {
	t.Helper()
	out := root
	if role != "" {
		out = withUser(t, root, role, "pw")
	}
	parsed, err := url.Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + database
	return parsed.String()
}
