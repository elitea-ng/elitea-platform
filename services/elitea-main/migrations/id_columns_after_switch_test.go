package migrations_test

// A migration above the last one that the switch to GUIDs saw (tenant 0276,
// shared 0437) must not add an id column with a literal number type.
//
// The switch runs once (issue 4476, ADR-0068). On a database that has been
// switched, a later migration finds every id already uuid, and nothing converts
// a column that it adds as integer or bigint: the code that writes a uuid into
// it fails. Before the switch the same column has to be a number, because the
// id_columns.json line says so and the switch converts it. So such a column
// takes the type that the id it points to has in the database NOW, read from the
// catalog, in a DO block with EXECUTE format(...): see tenant 0277 and 0278.
//
// The guard reads the statements of the migrations above those two numbers. It
// finds `ALTER TABLE ... ADD COLUMN name type` and the columns of `CREATE TABLE`
// whose type is smallint, integer, bigint or a serial, and whose table and
// column are an object id in id_columns.json. A statement that a DO block builds
// as text has no literal and is not seen, which is the way that is allowed.

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The last migrations that the switch converted.
const (
	lastSwitchedTenant = 276
	lastSwitchedShared = 437
)

var (
	lineComment  = regexp.MustCompile(`--[^\n]*`)
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	dollarBody   = regexp.MustCompile(`(?s)\$\$.*?\$\$`)
	numberType   = regexp.MustCompile(`(?i)^(smallint|integer|int|int2|int4|int8|bigint|smallserial|serial|bigserial)\b`)
	alterTable   = regexp.MustCompile(`(?is)\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?([\w."]+)\s+(.*)`)
	createTable  = regexp.MustCompile(`(?is)\bcreate\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?([\w."]+)\s*\((.*)\)`)
	addColumn    = regexp.MustCompile(`(?is)^add\s+column\s+(?:if\s+not\s+exists\s+)?"?(\w+)"?\s+(.*)$`)
	plainColumn  = regexp.MustCompile(`(?s)^"?(\w+)"?\s+(.*)$`)
)

// splitTop splits at the commas that are not inside parentheses.
func splitTop(text string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range text {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, text[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, text[start:])
}

// lastName is the table or column name without schema and quotes.
func lastName(name string) string {
	name = strings.ReplaceAll(name, `"`, "")
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

// literalNumberColumns lists the columns that a migration file adds with a
// literal number type, as "table.column".
func literalNumberColumns(sql string) []string {
	sql = blockComment.ReplaceAllString(lineComment.ReplaceAllString(sql, ""), "")
	// The body of a DO block is not read: it builds its statements as text.
	sql = dollarBody.ReplaceAllString(sql, "")
	var found []string
	for _, statement := range strings.Split(sql, ";") {
		if m := alterTable.FindStringSubmatch(statement); m != nil {
			table := lastName(m[1])
			for _, part := range splitTop(m[2]) {
				if c := addColumn.FindStringSubmatch(strings.TrimSpace(part)); c != nil && numberType.MatchString(strings.TrimSpace(c[2])) {
					found = append(found, table+"."+strings.ToLower(c[1]))
				}
			}
		}
		if m := createTable.FindStringSubmatch(statement); m != nil {
			table := lastName(m[1])
			for _, part := range splitTop(m[2]) {
				if c := plainColumn.FindStringSubmatch(strings.TrimSpace(part)); c != nil && numberType.MatchString(strings.TrimSpace(c[2])) {
					found = append(found, table+"."+strings.ToLower(c[1]))
				}
			}
		}
	}
	return found
}

// objectIDColumns reads the id_columns.json lines that are a number column of an
// object (no JSON path, a number type): "table.column" without the schema.
func objectIDColumns(t *testing.T, raw []byte) map[string]bool {
	t.Helper()
	var lines []idColumn
	if err := json.Unmarshal(raw, &lines); err != nil {
		t.Fatalf("read id_columns.json: %v", err)
	}
	out := map[string]bool{}
	for _, line := range lines {
		if line.Path != "" || line.Object == "" || !numberType.MatchString(line.Type) {
			continue
		}
		out[lastName(line.Table)+"."+strings.ToLower(line.Column)] = true
	}
	return out
}

// migrationNumber is the number at the start of a file name, or -1.
func migrationNumber(name string) int {
	base := name[strings.LastIndex(name, "/")+1:]
	end := strings.IndexByte(base, '_')
	if end < 0 {
		return -1
	}
	n, err := strconv.Atoi(base[:end])
	if err != nil {
		return -1
	}
	return n
}

// numberIDColumnsAfterTheSwitch names every migration above the switch that adds
// a listed object id with a literal number type.
func numberIDColumnsAfterTheSwitch(t *testing.T, files fs.FS, listed map[string]bool) []string {
	t.Helper()
	var problems []string
	for _, scope := range []struct {
		dir  string
		last int
	}{{"tenant", lastSwitchedTenant}, {"shared", lastSwitchedShared}} {
		entries, err := fs.ReadDir(files, scope.dir)
		if err != nil {
			t.Fatalf("read %s: %v", scope.dir, err)
		}
		for _, entry := range entries {
			number := migrationNumber(entry.Name())
			if number <= scope.last {
				continue
			}
			data, err := fs.ReadFile(files, scope.dir+"/"+entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			for _, column := range literalNumberColumns(string(data)) {
				if listed[column] {
					problems = append(problems, scope.dir+"/"+entry.Name()+": "+column)
				}
			}
		}
	}
	sort.Strings(problems)
	return problems
}

const afterTheSwitchMessage = "adds an object id as a literal number column. The switch to GUIDs runs once, so on a database that " +
	"has been switched nothing converts this column and a uuid cannot be written into it. Read the type of the id it points to " +
	"from the catalog and add the column in a DO block with EXECUTE format (see tenant 0277 and 0278)"

func TestNoMigrationAfterTheSwitchAddsANumberIDColumn(t *testing.T) {
	listed := objectIDColumns(t, platformmigrations.IDColumns)
	if len(listed) < 100 {
		t.Fatalf("id_columns.json lists %d number columns of objects, the guard reads too little", len(listed))
	}
	for _, problem := range numberIDColumnsAfterTheSwitch(t, platformmigrations.Files, listed) {
		t.Errorf("%s: %s", problem, afterTheSwitchMessage)
	}
}

func TestTheGuardOfNumberIDColumnsSeesTheWaysToAddOne(t *testing.T) {
	listed := map[string]bool{
		"inbound_webhooks.owner_id":             true,
		"inbound_webhook_deliveries.release_id": true,
		"inbound_webhook_deliveries.version_id": true,
		"inbound_webhooks.pending_owner_id":     true,
		"new_things.application_id":             true,
		"inbound_webhooks.max_waiting_approval": false,
	}
	files := fstest.MapFS{
		// At or below the last switched number: not read.
		"tenant/0276_old.sql": {Data: []byte(`ALTER TABLE inbound_webhooks ADD COLUMN pending_owner_id integer;`)},
		"shared/0437_old.sql": {Data: []byte(`ALTER TABLE inbound_webhooks ADD COLUMN pending_owner_id integer;`)},
		// A literal number column of a listed id, in a list of columns.
		"tenant/0277_list.sql": {Data: []byte(`
-- ALTER TABLE inbound_webhooks ADD COLUMN owner_id integer;  (a comment)
ALTER TABLE IF EXISTS p.inbound_webhook_deliveries
    ADD COLUMN IF NOT EXISTS version_id integer,
    ADD COLUMN IF NOT EXISTS release_id BIGINT NULL;`)},
		// A new table.
		"tenant/0278_table.sql": {Data: []byte(`CREATE TABLE IF NOT EXISTS new_things (
    id uuid PRIMARY KEY,
    application_id bigint NOT NULL,
    note text
);`)},
		// The allowed way, and a number column that is no id.
		"tenant/0279_dynamic.sql": {Data: []byte(`
DO $$ BEGIN
  EXECUTE format('ALTER TABLE inbound_webhooks ADD COLUMN pending_owner_id %s', 'uuid');
END $$;
ALTER TABLE inbound_webhooks ADD COLUMN max_waiting_approval integer;
ALTER TABLE inbound_webhooks ADD COLUMN owner_id uuid;`)},
		"shared/0438_shared.sql": {Data: []byte(`ALTER TABLE new_things ADD COLUMN application_id smallint;`)},
	}
	got := numberIDColumnsAfterTheSwitch(t, files, listed)
	want := []string{
		"shared/0438_shared.sql: new_things.application_id",
		"tenant/0277_list.sql: inbound_webhook_deliveries.release_id",
		"tenant/0277_list.sql: inbound_webhook_deliveries.version_id",
		"tenant/0278_table.sql: new_things.application_id",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the guard found\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
