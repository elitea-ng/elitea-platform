package guidswitch

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// The kinds of object that have a GUID.
const (
	KindProject      = "project"
	KindAgent        = "agent"
	KindAgentVersion = "agent_version"
	KindToolkit      = "toolkit"
	KindChat         = "chat"
	KindSkill        = "skill"
	KindSkillVersion = "skill_version"
	KindTeam         = "agent_team"
	// KindConfiguration is a configuration of a project. Its id stays a number
	// (the table has its own uuid column); the kind exists so that a pin of a
	// configuration can be rewritten to that uuid (decision 6).
	KindConfiguration  = "configuration"
	sharedProjectTable = "centry.project"
	sharedTeamTable    = "elitea_chat.agent_teams"
)

// tenantObjectTables maps the table of a project to the kind it holds.
var tenantObjectTables = map[string]string{
	"chat_conversations":   KindChat,
	"applications":         KindAgent,
	"application_versions": KindAgentVersion,
	"elitea_tools":         KindToolkit,
	"skills":               KindSkill,
	"skill_versions":       KindSkillVersion,
	"configuration":        KindConfiguration,
}

// Class is how a column holds its ids.
type Class int

// The classes of columns.
const (
	ClassScalar Class = iota // integer or bigint: becomes uuid
	ClassArray               // integer[] or bigint[]: becomes uuid[]
	ClassJSON                // jsonb with a path: ids inside, same type
	ClassText                // text: a number, or a key that holds one; same type
)

// Column is one line of the list that moves, with what the switch decided.
type Column struct {
	Entry
	Kind      string // "" when the object is not one kind
	Class     Class
	Own       bool // the id of an object table, which becomes its uuid
	ScopeCol  string
	ScopeExpr string // the rule that gives the project of a row, if any
	ScopeVia  *ScopeVia
	KindExpr  string // the rule that gives the kind of a row, if any
	Path      JSONPath
	// Defer says why the core does not handle the column. "" means it does.
	Defer string
	// Present is false when the table or the column is not in the database.
	Present bool
	// Converted is true when the catalog already shows the new type.
	Converted bool
}

// Table is the columns of one table that move.
type Table struct {
	Scope   string // ScopeShared or ScopeProject
	Schema  string // for the shared tables
	Name    string
	Columns []*Column
}

// Qualified is the quoted name for a table of the shared scope or of a project
// schema.
func (t *Table) Qualified(schema string) string {
	if t.Scope == ScopeShared {
		return pgx.Identifier{t.Schema, t.Name}.Sanitize()
	}
	return pgx.Identifier{schema, t.Name}.Sanitize()
}

// Plan is the list as the switch will carry it out.
type Plan struct {
	Shared   []*Table
	Project  []*Table
	Deferred []*Column
	Entries  []Entry
}

// Finding is a line of a Report.
type Finding struct {
	Column  string `json:"column"`
	Problem string `json:"problem"`
	Count   int64  `json:"count,omitempty"`
}

// Report is the result of the check.
type Report struct {
	Moving    int       `json:"moving"`
	Problems  []Finding `json:"problems"`
	Deferred  []Finding `json:"deferred"`
	Orphans   []Finding `json:"orphans"`
	Projects  int       `json:"projects"`
	Converted int       `json:"already_converted"`
	// Finished is true when the switch ran to its last step before.
	Finished bool `json:"finished,omitempty"`
}

// OK reports that nothing blocks the switch.
func (r Report) OK() bool { return len(r.Problems) == 0 }

func convertedType(t string) string {
	if strings.HasSuffix(t, "[]") {
		return "uuid[]"
	}
	return "uuid"
}

func classOf(e Entry) Class {
	switch {
	case e.Path != "":
		return ClassJSON
	case strings.HasSuffix(e.Type, "[]"):
		return ClassArray
	case e.Type == "text" || strings.HasPrefix(e.Type, "character varying"):
		return ClassText
	}
	return ClassScalar
}

type catalogColumn struct{ typ string }

// projectColumn is what the project schemas hold of one column: each type and the
// number of schemas that have it.
type projectColumn struct {
	types   map[string]int64
	schemas int64
}

// summary gives the type of the column when every schema agrees, or the odd type
// when they do not: a type that is neither the old nor the new one is the one
// that the plan reports. mixed says that the schemas hold both the old and the
// converted type.
func (p *projectColumn) summary(listed string) (catalogColumn, bool) {
	converted := convertedType(listed)
	var odd string
	for typ := range p.types {
		if typ != listed && typ != converted && (odd == "" || typ < odd) {
			odd = typ
		}
	}
	switch {
	case odd != "":
		return catalogColumn{odd}, false
	case listed != converted && p.types[listed] > 0 && p.types[converted] > 0:
		return catalogColumn{listed}, true
	case p.types[converted] > 0:
		return catalogColumn{converted}, false
	}
	return catalogColumn{listed}, false
}

// BuildPlan reads the catalog and decides, for each line that moves, whether
// the core handles it. It changes nothing.
func BuildPlan(ctx context.Context, pool *pgxpool.Pool, entries []Entry, rules Rules) (*Plan, Report, error) {
	plan := &Plan{Entries: entries}
	var report Report
	projects, err := projectNumbers(ctx, pool)
	if err != nil {
		return nil, report, err
	}
	report.Projects = len(projects)

	// The columns of the catalog: the shared tables, and every project schema
	// (a column that is wrong in one schema is wrong for the run, so one schema is
	// not a sample). The schemas are read by their names, not by the list of
	// projects, so a schema that the list does not know is read too.
	var sharedSchemas, sharedTables, projectTables []string
	haveShared := map[string]bool{}
	haveProject := map[string]bool{}
	for _, e := range entries {
		if !e.Moves() || e.Scope == ScopeAgentState {
			continue
		}
		if e.Scope == ScopeShared {
			schema, table, ok := strings.Cut(e.Table, ".")
			if !ok {
				return nil, report, fmt.Errorf("guidswitch: the shared table %q has no schema in the list", e.Table)
			}
			if !haveShared[e.Table] {
				haveShared[e.Table] = true
				sharedSchemas, sharedTables = append(sharedSchemas, schema), append(sharedTables, table)
			}
		} else if !haveProject[e.Table] {
			haveProject[e.Table] = true
			projectTables = append(projectTables, e.Table)
		}
	}
	catalog := map[string]catalogColumn{} // "schema.table.column", the shared tables
	haveTable := map[string]bool{}        // "schema.table", the shared tables that exist
	rows, err := pool.Query(ctx, `
SELECT n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod)
  FROM unnest($1::text[], $2::text[]) AS want(schema_name, table_name)
  JOIN pg_namespace AS n ON n.nspname = want.schema_name
  JOIN pg_class AS c ON c.relnamespace = n.oid AND c.relname = want.table_name AND c.relkind IN ('r', 'p')
  JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped`, sharedSchemas, sharedTables)
	if err != nil {
		return nil, report, fmt.Errorf("guidswitch: read the catalog: %w", err)
	}
	for rows.Next() {
		var schema, table, column, typ string
		if err := rows.Scan(&schema, &table, &column, &typ); err != nil {
			return nil, report, err
		}
		catalog[schema+"."+table+"."+column] = catalogColumn{typ}
		haveTable[schema+"."+table] = true
	}
	if err := rows.Err(); err != nil {
		return nil, report, err
	}
	// "table.column" of a project table: the types it has, and in how many schemas;
	// and the schemas that have the table, whatever columns it has.
	projectColumns := map[string]*projectColumn{}
	tableSchemas := map[string]int{}
	rows, err = pool.Query(ctx, `
SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod), count(*)
  FROM pg_namespace AS n
  JOIN pg_class AS c ON c.relnamespace = n.oid AND c.relname = ANY ($1::text[]) AND c.relkind IN ('r', 'p')
  JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 WHERE n.nspname ~ '^p_([0-9]+|[0-9a-f]{32})$'
 GROUP BY 1, 2, 3`, projectTables)
	if err != nil {
		return nil, report, fmt.Errorf("guidswitch: read the catalog of the project schemas: %w", err)
	}
	for rows.Next() {
		var table, column, typ string
		var n int64
		if err := rows.Scan(&table, &column, &typ, &n); err != nil {
			return nil, report, err
		}
		pc := projectColumns[table+"."+column]
		if pc == nil {
			pc = &projectColumn{types: map[string]int64{}}
			projectColumns[table+"."+column] = pc
		}
		pc.types[typ] += n
		pc.schemas += n
	}
	if err := rows.Err(); err != nil {
		return nil, report, err
	}
	rows, err = pool.Query(ctx, `
SELECT c.relname, count(*) FROM pg_namespace AS n
  JOIN pg_class AS c ON c.relnamespace = n.oid AND c.relname = ANY ($1::text[]) AND c.relkind IN ('r', 'p')
 WHERE n.nspname ~ '^p_([0-9]+|[0-9a-f]{32})$' GROUP BY 1`, projectTables)
	if err != nil {
		return nil, report, err
	}
	for rows.Next() {
		var table string
		var n int64
		if err := rows.Scan(&table, &n); err != nil {
			return nil, report, err
		}
		tableSchemas[table] = int(n)
	}
	if err := rows.Err(); err != nil {
		return nil, report, err
	}

	// The columns that can say which project a row belongs to: the numbers of
	// projects in the same table. A project column that keeps its number for
	// the evidence story is not one of them.
	siblingColumns := map[string][]string{}
	for _, e := range entries {
		if e.Moves() && e.Path == "" && e.Object == KindProject && e.OnDeleted != OnKeepNumber && e.Scope != ScopeAgentState && classOf(e) == ClassScalar {
			siblingColumns[e.Scope+" "+e.Table] = append(siblingColumns[e.Scope+" "+e.Table], e.Column)
		}
	}
	byTable := map[string]*Table{}
	for _, e := range entries {
		if !e.Moves() {
			continue
		}
		// The table of a service that has no database table here (it is not
		// installed, or it keeps its tables in a database of its own) has nothing to
		// convert. A table that exists must have the column, as any other.
		if e.FromProvider() && e.Scope == ScopeShared && !haveTable[e.Table] {
			continue
		}
		report.Moving++
		c := &Column{Entry: e, Class: classOf(e)}
		if e.Path != "" {
			c.Path, _ = ParsePath(e.Path)
		}
		reason := deferral(e, c)
		if reason == "" {
			// A column that belongs with a deferred one is deferred too, also when
			// its own kind is clear: both must change in the same story.
			reason = rules.Later[e.Key()]
		}
		if reason != "" {
			c.Defer = reason
			plan.Deferred = append(plan.Deferred, c)
			report.Deferred = append(report.Deferred, Finding{Column: e.Key(), Problem: reason})
			continue
		}
		var have catalogColumn
		var present bool
		var mixed bool
		var schemaCount int
		if e.Scope == ScopeShared {
			schema, table, _ := strings.Cut(e.Table, ".")
			have, present = catalog[schema+"."+table+"."+e.Column]
			schemaCount = 1
		} else if pc := projectColumns[e.Table+"."+e.Column]; pc != nil {
			present = true
			schemaCount = tableSchemas[e.Table]
			have, mixed = pc.summary(e.Type)
			if int(pc.schemas) < schemaCount {
				report.Problems = append(report.Problems, Finding{Column: e.Key(), Problem: fmt.Sprintf("the column is in the list and missing in %d of %d project schemas", schemaCount-int(pc.schemas), schemaCount)})
				continue
			}
		} else {
			schemaCount = tableSchemas[e.Table]
		}
		c.Present = present
		switch {
		case e.Scope != ScopeShared && schemaCount == 0:
			// No project schema has the table: nothing to check for a project table.
		case !present:
			report.Problems = append(report.Problems, Finding{Column: e.Key(), Problem: "the column is in the list and not in the database"})
			continue
		case mixed:
			// Some schemas are converted and some are not: a run that went on after a
			// stop. The units that are done are skipped; the others convert.
		case have.typ == convertedType(e.Type):
			c.Converted = true
			report.Converted++
		case have.typ != e.Type:
			report.Problems = append(report.Problems, Finding{Column: e.Key(), Problem: fmt.Sprintf("the type is %s and the list says %s", have.typ, e.Type)})
			continue
		}
		kind, err := kindOf(e, rules)
		if err != nil {
			c.Defer = err.Error()
			if later := rules.Later[e.Key()]; later != "" {
				c.Defer = later
			}
			plan.Deferred = append(plan.Deferred, c)
			report.Deferred = append(report.Deferred, Finding{Column: e.Key(), Problem: c.Defer})
			continue
		}
		c.Kind = kind.name
		c.KindExpr = kind.expr
		c.Own = e.Column == "id" && ownTable(e) != ""
		if e.Scope == ScopeShared && c.Kind != KindProject && !c.Own {
			var beside []string
			for _, name := range siblingColumns[e.Scope+" "+e.Table] {
				if name != e.Column {
					beside = append(beside, name)
				}
			}
			switch {
			case rules.Scope[e.Key()] != "":
				c.ScopeExpr = rules.Scope[e.Key()]
			case rules.Via[e.Key()].Name != "":
				via := rules.Via[e.Key()]
				c.ScopeVia = &via
			case len(beside) == 1:
				c.ScopeCol = beside[0]
			default:
				report.Problems = append(report.Problems, Finding{Column: e.Key(), Problem: fmt.Sprintf(
					"the project of the row is not clear: the table has %d project columns %v, and Rules.Scope and Rules.Via have no rule", len(beside), beside)})
				continue
			}
		}
		if e.Scope == ScopeProject && c.Kind != KindProject && !c.Own && rules.Scope[e.Key()] != "" {
			// A project table whose row names another scope than its own project: the
			// listing of a Marketplace version.
			c.ScopeExpr = rules.Scope[e.Key()]
		}
		t := byTable[e.Scope+" "+e.Table]
		if t == nil {
			t = &Table{Scope: e.Scope, Name: e.Table}
			if e.Scope == ScopeShared {
				t.Schema, t.Name, _ = strings.Cut(e.Table, ".")
			}
			byTable[e.Scope+" "+e.Table] = t
			if e.Scope == ScopeShared {
				plan.Shared = append(plan.Shared, t)
			} else {
				plan.Project = append(plan.Project, t)
			}
		}
		t.Columns = append(t.Columns, c)
	}
	for _, t := range byTable {
		// A text or JSON path that holds a project is rewritten after the other
		// columns of its table: they may read the number in it to find the project
		// of the row (Rules.Scope), for instance the project that a participant
		// names beside its agent number.
		sort.SliceStable(t.Columns, func(i, j int) bool { return !isProjectLast(t.Columns[i]) && isProjectLast(t.Columns[j]) })
	}
	sortTables := func(ts []*Table) {
		sort.Slice(ts, func(i, j int) bool { return ts[i].Schema+"."+ts[i].Name < ts[j].Schema+"."+ts[j].Name })
	}
	sortTables(plan.Shared)
	sortTables(plan.Project)
	sort.Slice(report.Problems, func(i, j int) bool { return report.Problems[i].Column < report.Problems[j].Column })
	return plan, report, nil
}

// isProjectLast says that a column or path holds a project that other paths of
// the table may read as the project of their row.
func isProjectLast(c *Column) bool {
	return isTextProject(c) || (c.Class == ClassJSON && c.Object == KindProject)
}

// isTextProject says that the column holds the number of a project as text.
func isTextProject(c *Column) bool { return c.Class == ClassText && c.Kind == KindProject }

// ownTable gives the kind whose table this line is, or "".
func ownTable(e Entry) string {
	if e.Scope == ScopeShared {
		switch e.Table {
		case sharedProjectTable:
			return KindProject
		case sharedTeamTable:
			return KindTeam
		}
		return ""
	}
	return tenantObjectTables[e.Table]
}

func deferral(e Entry, c *Column) string {
	switch {
	case e.Scope == ScopeAgentState:
		return "the agent-state database has its own URL, and its sessions are deleted at the switch: story #4481 (paused runs and agent sessions)"
	case e.OnDeleted == OnKeepNumber:
		return "keep-number: the old number stays beside the GUID, done by a plug-in step (the frozen definition of releases: DigestSteps; audit and legal holds: story #4480)"
	}
	return ""
}

type kindRule struct{ name, expr string }

func kindOf(e Entry, rules Rules) (kindRule, error) {
	// A rule of the column wins over the object that the list names: the list
	// says "agent_version" for a column that also holds the version of a listing,
	// and only the rule knows which row holds which.
	if expr := rules.Kind[e.Key()]; expr != "" {
		return kindRule{expr: expr}, nil
	}
	switch e.Object {
	case KindProject, KindAgent, KindAgentVersion, KindToolkit, KindChat, KindSkill, KindSkillVersion, KindTeam, KindConfiguration:
		return kindRule{name: e.Object}, nil
	}
	return kindRule{}, fmt.Errorf("the object is %q: several kinds or none, and Rules.Kind has no rule", e.Object)
}

// projectNumbers lists the projects whose schema exists. After the map step it
// reads the map, because centry.project has no numbers any more.
func projectNumbers(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}) ([]int64, error) {
	var haveMap bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('elitea_switch.guid_map') IS NOT NULL`).Scan(&haveMap); err != nil {
		return nil, err
	}
	// A database without the table of projects (the database of a service that
	// keeps its tables apart) lists the projects only through the map.
	var haveProjects bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('centry.project') IS NOT NULL`).Scan(&haveProjects); err != nil {
		return nil, err
	}
	source := `SELECT NULL::bigint WHERE false`
	if haveProjects {
		source = `SELECT id FROM centry.project`
	}
	if haveMap {
		var projects int64
		if err := q.QueryRow(ctx, `SELECT count(*) FROM elitea_switch.guid_map WHERE kind = 'project'`).Scan(&projects); err != nil {
			return nil, err
		}
		if projects > 0 {
			source = `SELECT old_id FROM elitea_switch.guid_map WHERE kind = 'project'`
		}
	}
	rows, err := q.Query(ctx, `SELECT n FROM (`+source+`) AS p(n) ORDER BY n`)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	var present []int64
	for _, id := range all {
		name, err := tenantschema.LegacyNameInt(id)
		if err != nil {
			continue
		}
		var exists bool
		if err := q.QueryRow(ctx, `SELECT to_regnamespace($1) IS NOT NULL`, name).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			present = append(present, id)
		}
	}
	return present, nil
}
