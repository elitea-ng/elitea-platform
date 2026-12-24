// Package sqlsweep checks every SQL text of the server against the converted
// (GUID) database. It is a repeatable sweep, not a unit test: a compile-time
// check cannot see a query that still names a removed column or compares a
// GUID column with a number, and it fails only when a request runs it.
//
//	ELITEA_TEST_DATABASE_URL=postgres://... go test ./internal/infra/db/sqlsweep
//
// It runs with the other PostgreSQL tests of ci-go and skips when no server is
// configured. A new misfit fails it. A text that cannot be judged alone is
// listed in knownFindings, with the reason; an entry that no longer matches
// anything fails too, so the table cannot go stale.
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
	statement  = regexp.MustCompile(`(?is)^\s*(select|insert|update|delete|with)\s`)
	tenantName = regexp.MustCompile(`p_[0-9a-f]{32}`)
	schemaVb   = regexp.MustCompile(`"?%(?:\[\d+\])?s"?\.`)
	otherVb    = regexp.MustCompile(`%(?:\[\d+\])?[a-zA-Z]`)
	// codes that mean the text does not fit the schema.
	misfit = map[string]bool{
		"42703": true, "42P01": true, "42883": true, "42804": true, "22P02": true,
		"42846": true, "42P10": true, "42809": true, "42P02": false,
	}
)

// knownFindings are the texts that PREPARE refuses and that are right all the
// same. The key is the file, then the message with the tenant schema written as
// <tenant>.
var knownFindings = map[string]string{
	"internal/api/gateway/llm_proxy_models.go|missing FROM-clause entry for table \"m\"":                            "a fragment: joined to a query built around it",
	"internal/api/v2/security/aggregate_store.go|missing FROM-clause entry for table \"s\"":                         "a fragment: joined to a query built around it",
	"internal/api/v2/eliteacore/audit.go|relation \"a\" does not exist":                                             "a fragment: the alias comes from the query around it",
	"internal/infra/db/repos/conversation_archives.go|relation \"visible\" does not exist":                          "a fragment: the CTE is written by the query around it",
	"internal/infra/db/repos/entitlements.go|relation \"grp\" does not exist":                                       "a fragment: the CTE is written by the query around it",
	"internal/infra/identityrepo/reserved_domain.go|missing FROM-clause entry for table \"owner\"":                  "a fragment: joined to a query built around it",
	"internal/infra/identityrepo/reserved_domain.go|missing FROM-clause entry for table \"provider\"":               "a fragment: joined to a query built around it",
	"internal/api/v2/applications/handler.go|relation \"<tenant>.application_tools\" does not exist":                "a table of old tenants only; the code asks to_regclass first",
	"internal/api/v2/applications/legacy_tools.go|relation \"<tenant>.application_tools\" does not exist":           "a table of old tenants only; the code asks to_regclass first",
	"internal/api/v2/mcp/internal_applications_version.go|relation \"<tenant>.application_tools\" does not exist":   "a table of old tenants only; the code asks to_regclass first",
	"internal/infra/db/repos/applications.go|relation \"<tenant>.application_tools\" does not exist":                "a table of old tenants only; the code asks to_regclass first",
	"internal/freshdb/mode.go|operator does not exist: uuid = integer":                                              "reads a database that is not converted yet: the converted one is told apart before",
	"internal/api/v2/eliteacore/author_lookup.go|relation \"<tenant>.prompt_collections\" does not exist":           "a table of old tenants only; a failed read answers an empty list",
	"internal/api/v2/eliteacore/collection_owner.go|relation \"<tenant>.prompt_collections\" does not exist":        "a table of old tenants only; a failed read answers an empty list",
	"internal/api/v2/eliteacore/handler.go|relation \"<tenant>.prompt_collections\" does not exist":                 "a table of old tenants only; a failed read answers an empty list",
	"internal/infra/db/repos/orchestrator_capabilities.go|relation \"<tenant>.social_folder_items\" does not exist": "folder access is installed per project; the code checks for it first",
	"internal/infra/db/repos/worker_principal_sources.go|relation \"<tenant>.social_folder_items\" does not exist":  "folder access is installed per project; the code checks for it first",
}

type finding struct{ where, code, message, sql string }

func TestEverySQLTextFitsTheConvertedSchema(t *testing.T) {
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
	used := map[string]bool{}
	for _, f := range findings {
		key := strings.SplitN(f.where, ":", 2)[0] + "|" + tenantName.ReplaceAllString(f.message, "<tenant>")
		if _, known := knownFindings[key]; known {
			used[key] = true
			continue
		}
		t.Errorf("%s: %s %s\n    %s", f.where, f.code, f.message, f.sql)
	}
	for key := range knownFindings {
		if !used[key] {
			t.Errorf("knownFindings has an entry that matches nothing any more: %s", key)
		}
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
