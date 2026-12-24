// Package sqlsweep checks every SQL text of the server against the converted
// (GUID) database. It is a repeatable sweep, not a unit test: a compile-time
// check cannot see a query that still names a removed column or compares a
// GUID column with a number, and it fails only when a request runs it.
//
//	ELITEA_SQL_SWEEP=1 ELITEA_TEST_DATABASE_URL=postgres://... go test ./internal/infra/db/sqlsweep
//
// Each string literal of the non-test Go code that starts like a statement is
// PREPAREd against a database that dbtest made and converted. Only the errors
// that say "the statement does not fit this schema" are findings: an undefined
// column, table, function or operator, a type mismatch, a bad cast. A text that
// is built at run time (a format verb that is not a schema name) is skipped, as
// is a text that PostgreSQL cannot parse alone.
package sqlsweep

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// legacy lists the directories that work on the old numbers on purpose.
var legacy = []string{
	"internal/guidswitch", "internal/guidswitchstores", "internal/guids", "internal/upgrade",
	"internal/infra/storage/guidnames", "internal/infra/vectorguids", "internal/infra/legacypgvector",
	"internal/infra/db/dbtest", "internal/infra/db/sqlsweep", "cmd/elitea-migrate", "migrations",
	"internal/infra/db/migrate",
}

var (
	statement = regexp.MustCompile(`(?is)^\s*(select|insert|update|delete|with)\s`)
	schemaVb  = regexp.MustCompile(`"?%(?:\[\d+\])?s"?\.`)
	otherVb   = regexp.MustCompile(`%(?:\[\d+\])?[a-zA-Z]`)
	// codes that mean the text does not fit the schema.
	misfit = map[string]bool{
		"42703": true, "42P01": true, "42883": true, "42804": true, "22P02": true,
		"42846": true, "42P10": true, "42809": true, "42P02": false,
	}
)

type finding struct{ where, code, message, sql string }

func TestEverySQLTextFitsTheConvertedSchema(t *testing.T) {
	if os.Getenv("ELITEA_SQL_SWEEP") != "1" {
		t.Skip("set ELITEA_SQL_SWEEP=1 to run the sweep")
	}
	db := dbtest.New(t)
	schema := db.Schema(dbtest.DefaultProject)
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	texts := collect(t, root)
	ctx := context.Background()
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// A statement that names no schema runs in the tenant schema of its project.
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema+", public"); err != nil {
		t.Fatal(err)
	}
	var findings []finding
	skipped, checked := 0, 0
	for _, text := range texts {
		sql := text.sql
		sql = strings.ReplaceAll(sql, "%%", "\x00")
		sql = schemaVb.ReplaceAllString(sql, schema+".")
		if otherVb.MatchString(sql) {
			skipped++
			continue
		}
		sql = strings.ReplaceAll(sql, "\x00", "%")
		checked++
		err := prepare(ctx, conn.Conn(), sql)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && misfit[pgErr.Code] {
			findings = append(findings, finding{text.where, pgErr.Code, pgErr.Message, oneLine(sql)})
		}
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].where < findings[j].where })
	t.Logf("%d texts found, %d prepared, %d skipped (built at run time)", len(texts), checked, skipped)
	for _, f := range findings {
		t.Errorf("%s: %s %s\n    %s", f.where, f.code, f.message, f.sql)
	}
}

func prepare(ctx context.Context, conn *pgx.Conn, sql string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Conn().PgConn().Prepare(ctx, "sweep", sql, nil)
	return err
}

type text struct{ where, sql string }

func collect(t *testing.T, root string) []text {
	t.Helper()
	var out []text
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			for _, skip := range legacy {
				if rel == skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil || len(value) < 20 || !statement.MatchString(value) || !strings.ContainsAny(value, " \n") {
				return true
			}
			out = append(out, text{rel + ":" + strconv.Itoa(fset.Position(lit.Pos()).Line), value})
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240] + "..."
	}
	return s
}
