package eliteacore_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// Every column of every table that a backup reads is decided: carried or not.
// A new column fails this test until a person lists it with a reason. A listed
// column that is not in the table any more fails it too. Removing the loop over
// the catalog makes the test pass with a new column undecided: it fails then.
func TestEveryColumnOfEveryBackupTableIsDecided(t *testing.T) {
	pool := newImportLinkPool(t)
	ctx := context.Background()
	var problems []string
	for _, table := range projectbackup.ReadTables {
		if _, ok := projectbackup.TenantTables[table]; ok {
			continue
		}
		rows, err := pool.Query(ctx, `SELECT column_name || ':' || data_type FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 ORDER BY ordinal_position`, schemaOf(1), table)
		if err != nil {
			t.Fatal(err)
		}
		var columns []string
		for rows.Next() {
			var column string
			if err := rows.Scan(&column); err != nil {
				t.Fatal(err)
			}
			columns = append(columns, column)
		}
		rows.Close()
		problems = append(problems, fmt.Sprintf("TABLE %s is read and has no rule; columns: %s", table, strings.Join(columns, " ")))
	}
	names := make([]string, 0, len(projectbackup.TenantTables))
	for name := range projectbackup.TenantTables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, table := range names {
		rule := projectbackup.TenantTables[table]
		rows, err := pool.Query(ctx, `SELECT column_name FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2`, schemaOf(1), table)
		if err != nil {
			t.Fatal(err)
		}
		actual := map[string]bool{}
		for rows.Next() {
			var column string
			if err := rows.Scan(&column); err != nil {
				t.Fatal(err)
			}
			actual[column] = true
		}
		rows.Close()
		if len(actual) == 0 {
			problems = append(problems, fmt.Sprintf("%s: the table is not in the tenant schema", table))
			continue
		}
		decided := map[string]bool{}
		for _, column := range rule.Include {
			if decided[column] {
				problems = append(problems, fmt.Sprintf("%s.%s: decided twice", table, column))
			}
			decided[column] = true
		}
		for column, reason := range rule.Exclude {
			if decided[column] {
				problems = append(problems, fmt.Sprintf("%s.%s: decided twice", table, column))
			}
			if strings.TrimSpace(reason) == "" {
				problems = append(problems, fmt.Sprintf("%s.%s: excluded without a reason", table, column))
			}
			decided[column] = true
		}
		var undecided, stale []string
		for column := range actual {
			if !decided[column] {
				undecided = append(undecided, column)
			}
		}
		for column := range decided {
			if !actual[column] {
				stale = append(stale, column)
			}
		}
		sort.Strings(undecided)
		sort.Strings(stale)
		if len(undecided) > 0 {
			problems = append(problems, fmt.Sprintf("%s: undecided columns: %s", table, strings.Join(undecided, " ")))
		}
		if len(stale) > 0 {
			problems = append(problems, fmt.Sprintf("%s: listed but not in the table: %s", table, strings.Join(stale, " ")))
		}
	}
	if len(problems) > 0 {
		t.Fatalf("the column registry is not complete:\n%s", strings.Join(problems, "\n"))
	}
}

// The code that reads a project for a backup names its columns. Putting a
// SELECT * (or a table.* or a RETURNING *) in any of these files fails this test.
func TestBackupSqlNeverSelectsStar(t *testing.T) {
	star := regexp.MustCompile(`(?i)select\s+(distinct\s+)?\*|\b[a-z_]+\.\*|returning\s+\*`)
	files := []string{
		"backup_source.go", "backup_source_automation.go", "backup_sink.go", "backup_sink_automation.go", "backup_members.go", "backup_history.go",
		"backup_chats_source.go", "backup_chats_sink.go",
		"export_import.go", "export_nested.go", "export_blueprint.go",
		"../../../infra/db/repos/skills_restore_files.go", "../../../infra/db/repos/project_backup_bucket.go",
		"../../../projectbackup/store.go",
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.FromSlash(file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for number, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if star.MatchString(line) {
				t.Errorf("%s:%d selects a star: %s", file, number+1, trimmed)
			}
		}
	}
}
