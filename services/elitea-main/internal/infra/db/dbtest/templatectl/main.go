// Command templatectl gives a test of another module a private converted
// database. The gateway is a standalone module and cannot import dbtest, so its
// tests build this command and call it: it makes sure the converted template
// exists on the server (the same template dbtest.New copies) and creates one
// database from it.
//
//	templatectl <new database name>
//
// The server is ELITEA_TEST_DATABASE_URL, as for every PostgreSQL test. The
// command prints nothing on success. It is used by tests only.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "templatectl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) != 1 || !namePattern.MatchString(args[0]) {
		return errors.New("usage: templatectl <database name: lower-case letters, digits, underscore>")
	}
	server := dbtest.ServerURL()
	if server == "" {
		return fmt.Errorf("set %s", dbtest.ServerURLEnv)
	}
	ctx, cancel := dbtest.BuildContext(ctx)
	defer cancel()
	pool, err := pgxpool.New(ctx, server)
	if err != nil {
		return fmt.Errorf("open the server: %w", err)
	}
	defer pool.Close()
	template, err := dbtest.EnsureTemplate(ctx, pool, dbtest.ConvertedSpec())
	if err != nil {
		return fmt.Errorf("build the converted template: %w", err)
	}
	return dbtest.CreateFromTemplate(ctx, pool, template, args[0])
}
