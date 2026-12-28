package eliteacore_test

// The catalogue test of project backup (issue 3920): every table of a tenant
// schema, and every shared table with a project id, is in exactly one reviewed
// list: backed up, left out on purpose (with the reason that the person reads),
// or derived/technical. A table that is in none of them fails, and so does a
// list entry for a table that no longer exists. The failure names ALL such
// tables at once.

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

func TestEveryTableOfAProjectIsDecidedForBackup(t *testing.T) {
	pool := newImportLinkPool(t)
	ctx := context.Background()
	decided := map[string]string{}
	mark := func(table, kind string) {
		if previous, ok := decided[table]; ok {
			t.Errorf("%s is in two lists: %s and %s", table, previous, kind)
		}
		decided[table] = kind
	}
	for table := range projectbackup.TenantTables {
		mark("tenant."+table, "backed up")
	}
	for table := range projectbackup.BackedUpOther {
		mark("tenant."+table, "backed up (other)")
	}
	for table, left := range projectbackup.LeftOut {
		if strings.TrimSpace(left.Reason) == "" {
			t.Errorf("tenant.%s is left out with no reason", table)
		}
		mark("tenant."+table, "left out")
	}
	for table, reason := range projectbackup.Technical {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("tenant.%s is technical with no reason", table)
		}
		mark("tenant."+table, "technical")
	}
	for table := range projectbackup.SharedBackedUp {
		mark("shared."+table, "backed up (shared)")
	}
	for table, left := range projectbackup.SharedLeftOut {
		if strings.TrimSpace(left.Reason) == "" {
			t.Errorf("shared %s is left out with no reason", table)
		}
		mark("shared."+table, "left out")
	}
	for table, reason := range projectbackup.SharedTechnical {
		mark("shared."+table, "technical ("+reason+")")
	}

	present := map[string]bool{}
	rows, err := pool.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = $1 AND table_type = 'BASE TABLE'`, schemaOf(1))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		present["tenant."+name] = true
	}
	rows.Close()
	if len(present) < 20 {
		t.Fatalf("only %d tables in the tenant schema: the test reads the wrong schema", len(present))
	}
	shared, err := pool.Query(ctx, `
		SELECT DISTINCT c.table_schema || '.' || c.table_name
		FROM information_schema.columns c JOIN information_schema.tables t
		  ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
		WHERE c.table_schema IN ('public', 'centry') AND c.column_name IN ('project_id', 'project_guid')`)
	if err != nil {
		t.Fatal(err)
	}
	for shared.Next() {
		var name string
		if err := shared.Scan(&name); err != nil {
			t.Fatal(err)
		}
		present["shared."+name] = true
	}
	shared.Close()

	var unknown, stale []string
	for table := range present {
		if _, ok := decided[table]; !ok {
			unknown = append(unknown, table)
		}
	}
	for table := range decided {
		if !present[table] {
			stale = append(stale, table)
		}
	}
	sort.Strings(unknown)
	sort.Strings(stale)
	if len(unknown) > 0 {
		t.Errorf("%d tables are in no list of projectbackup/coverage.go (decide each: backed up, left out with a reason, or technical):\n%s", len(unknown), strings.Join(unknown, "\n"))
	}
	if len(stale) > 0 {
		t.Errorf("%d list entries name a table that does not exist:\n%s", len(stale), strings.Join(stale, "\n"))
	}
}
