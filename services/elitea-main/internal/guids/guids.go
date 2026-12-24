// Package guids makes sure that every project, agent team, chat, agent, agent
// version, toolkit, skill and skill version has exactly one GUID, unique in the
// deployment (issue 4470).
//
// The migrations (shared 0407, tenant 0266) add the columns and fill what is
// missing. A history is one transaction, so they leave what would hold a lock
// for long, and what needs more than one project, to Finish: elitea-migrate
// runs it after the histories.
//
//   - A large table has CHECK (uuid IS NOT NULL) NOT VALID after the migration.
//     Finish validates it, which blocks no reader or writer, and turns it into
//     NOT NULL.
//   - A GUID that two objects hold is settled by the rule of settle.
//   - A table without a unique index gets one, built CONCURRENTLY.
//
// Check reads the present state and changes nothing. The switch to GUIDs may
// start only when its Report is Complete.
package guids

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Object kinds, as a Report names them.
const (
	KindProject = "project"
	KindTeam    = "agent_team"
)

// tenantTables are the tables of a project that hold objects with a GUID.
var tenantTables = map[string]string{
	"chat_conversations":   "chat",
	"applications":         "agent",
	"application_versions": "agent_version",
	"elitea_tools":         "toolkit",
	"skills":               "skill",
	"skill_versions":       "skill_version",
}

// Object is one object that shares its GUID with another.
type Object struct {
	Kind      string `json:"kind"`
	ProjectID int64  `json:"project_id"`
	ID        int64  `json:"id"`
	// Stored reports that something in the database holds the GUID for this
	// object, so it cannot be replaced.
	Stored bool `json:"stored"`

	created time.Time
}

// Duplicate is one GUID that several objects hold.
type Duplicate struct {
	GUID    string   `json:"guid"`
	Objects []Object `json:"objects"`
}

// Report is the state of the GUIDs of a deployment.
type Report struct {
	// Objects counts the objects of each kind.
	Objects map[string]int64 `json:"objects"`
	// Missing counts the objects without a GUID.
	Missing int64 `json:"missing"`
	// Duplicates are the GUIDs that more than one object holds.
	Duplicates []Duplicate `json:"duplicates"`
	// Unenforced names the tables whose column still admits NULL or has no
	// unique index.
	Unenforced []string `json:"unenforced"`
}

// Complete reports that every object has a GUID of its own and that the
// database keeps it so.
func (r Report) Complete() bool {
	return r.Missing == 0 && len(r.Duplicates) == 0 && len(r.Unenforced) == 0
}

// Finish completes what the migrations left, settles shared GUIDs and records
// the result in elitea_runtime.guid_check. It is idempotent.
//
// Every project must have the current history. The search for shared GUIDs reads
// every object once, so it runs until it has found nothing left to settle, and
// is then not repeated on later upgrades. After the switch to GUIDs there is
// nothing to complete: the id of every object is its GUID.
func Finish(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	if done, err := converted(ctx, pool); err != nil || done {
		return err
	}
	tables, err := objectTables(ctx, pool)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if !table.present || table.notNull {
			continue
		}
		// No NULL can be stored any more: a table that stays locked is not a
		// reason to fail the upgrade. The next run tries again.
		if err := enforceNotNull(ctx, pool, table); err != nil {
			logger.WarnContext(ctx, "guids: the column is not NOT NULL yet; the next migration run tries again",
				"table", table.name(), "err", err)
		}
	}
	settled := false
	if err := pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.guid_check WHERE missing = 0 AND duplicates = '[]'::jsonb)`).Scan(&settled); err != nil {
		return fmt.Errorf("guids: read the last check: %w", err)
	}
	unique := !slices.ContainsFunc(tables, func(t objectTable) bool { return t.present && !t.unique })
	if settled && unique {
		return nil
	}

	report, err := scan(ctx, pool, tables)
	if err != nil {
		return err
	}
	left := []Duplicate{}
	for _, duplicate := range report.Duplicates {
		rest, err := settle(ctx, pool, duplicate, logger)
		if err != nil {
			return err
		}
		if rest != nil {
			left = append(left, *rest)
			logger.WarnContext(ctx, "guids: several objects hold one GUID and each is stored elsewhere; nothing was changed",
				"guid", rest.GUID, "objects", rest.Objects)
		}
	}
	for _, table := range tables {
		if !table.present || table.unique {
			continue
		}
		if err := buildUniqueIndex(ctx, pool, table); err != nil {
			logger.WarnContext(ctx, "guids: the unique index could not be built; the next migration run tries again",
				"table", table.name(), "err", err)
		}
	}
	encoded, err := json.Marshal(left)
	if err != nil {
		return fmt.Errorf("guids: encode the check: %w", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.guid_check (checked_at, missing, duplicates) VALUES (clock_timestamp(), $1, $2::jsonb)
ON CONFLICT (only_row) DO UPDATE SET checked_at = EXCLUDED.checked_at, missing = EXCLUDED.missing, duplicates = EXCLUDED.duplicates`,
		report.Missing, string(encoded)); err != nil {
		return fmt.Errorf("guids: record the check: %w", err)
	}
	logger.InfoContext(ctx, "guids: checked", "objects", report.Objects, "missing", report.Missing,
		"shared", len(report.Duplicates), "unsettled", len(left))
	return nil
}

// Check reads the GUIDs of every object. It changes nothing.
func Check(ctx context.Context, pool *pgxpool.Pool) (Report, error) {
	if done, err := converted(ctx, pool); err != nil || done {
		return Report{Objects: map[string]int64{}, Duplicates: []Duplicate{}, Unenforced: []string{}}, err
	}
	tables, err := objectTables(ctx, pool)
	if err != nil {
		return Report{}, err
	}
	report, err := scan(ctx, pool, tables)
	if err != nil {
		return Report{}, err
	}
	for i := range report.Duplicates {
		for j := range report.Duplicates[i].Objects {
			object := &report.Duplicates[i].Objects[j]
			if object.Stored, err = stored(ctx, pool, *object, report.Duplicates[i].GUID); err != nil {
				return Report{}, err
			}
		}
	}
	return report, nil
}

// converted reports that the switch to GUIDs ran: the project id is a GUID, and
// the primary keys keep every id present and unique.
func converted(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var kind string
	if err := pool.QueryRow(ctx, `
SELECT format_type(atttypid, atttypmod) FROM pg_attribute
 WHERE attrelid = 'centry.project'::regclass AND attname = 'id' AND NOT attisdropped`).Scan(&kind); err != nil {
		return false, fmt.Errorf("guids: read the type of the project id: %w", err)
	}
	return kind == "uuid", nil
}

/* ── tables ────────────────────────────────────────────────────────────── */

type objectTable struct {
	schema, table, kind string
	projectID           int64
	present             bool // the uuid column exists
	notNull, unique     bool
	created             bool // the table has created_at
}

func (t objectTable) name() string   { return t.schema + "." + t.table }
func (t objectTable) quoted() string { return pgx.Identifier{t.schema, t.table}.Sanitize() }

// objectTables lists the tables of every usable project (the same projects
// elitea-migrate -all-tenants migrates) and the two shared ones.
func objectTables(ctx context.Context, pool *pgxpool.Pool) ([]objectTable, error) {
	names := make([]string, 0, len(tenantTables))
	for name := range tenantTables {
		names = append(names, name)
	}
	rows, err := pool.Query(ctx, `
WITH wanted AS (
    SELECT 'centry' AS schema_name, 'project' AS table_name, 0::bigint AS project_id
    UNION ALL SELECT 'elitea_chat', 'agent_teams', 0
    UNION ALL SELECT `+tenantschema.SQLName("project.id")+`, t.name, project.id
      FROM centry.project AS project CROSS JOIN unnest($1::text[]) AS t(name)
     WHERE project.create_success
)
SELECT wanted.schema_name, wanted.table_name, wanted.project_id, guid.attnum IS NOT NULL, COALESCE(guid.attnotnull, false),
       EXISTS (SELECT 1 FROM pg_index AS i
                WHERE i.indrelid = c.oid AND i.indisunique AND i.indisvalid AND i.indnkeyatts = 1
                  AND i.indpred IS NULL AND i.indkey[0] = guid.attnum),
       EXISTS (SELECT 1 FROM pg_attribute AS a WHERE a.attrelid = c.oid AND a.attname = 'created_at' AND NOT a.attisdropped)
  FROM wanted
  JOIN pg_namespace AS n ON n.nspname = wanted.schema_name
  JOIN pg_class AS c ON c.relnamespace = n.oid AND c.relname = wanted.table_name AND c.relkind = 'r'
  LEFT JOIN pg_attribute AS guid ON guid.attrelid = c.oid AND guid.attname = 'uuid' AND guid.attnum > 0 AND NOT guid.attisdropped
 ORDER BY wanted.project_id, wanted.table_name`, names)
	if err != nil {
		return nil, fmt.Errorf("guids: list the tables: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (objectTable, error) {
		var t objectTable
		err := row.Scan(&t.schema, &t.table, &t.projectID, &t.present, &t.notNull, &t.unique, &t.created)
		switch t.table {
		case "project":
			t.kind = KindProject
		case "agent_teams":
			t.kind = KindTeam
		default:
			t.kind = tenantTables[t.table]
		}
		return t, err
	})
}

const (
	lockTimeout  = 2 * time.Second
	lockAttempts = 5
)

// withShortLock runs the statements in one transaction that waits at most
// lockTimeout for each lock, and starts again a few times when it does not get
// one. Statements that queued behind the request go first in between.
func withShortLock(ctx context.Context, pool *pgxpool.Pool, statements ...string) error {
	var err error
	for attempt := 1; attempt <= lockAttempts; attempt++ {
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = %d", lockTimeout.Milliseconds())); err != nil {
				return err
			}
			for _, statement := range statements {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		})
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || (pgErr.Code != "55P03" && pgErr.Code != "40P01") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
		}
	}
	return err
}

func enforceNotNull(ctx context.Context, pool *pgxpool.Pool, table objectTable) error {
	constraint := pgx.Identifier{table.table + "_uuid_present"}.Sanitize()
	// The migration added the constraint; adding it again covers a table that
	// has none. VALIDATE reads the table under a lock that blocks no row
	// access, and SET NOT NULL then trusts the constraint and reads nothing.
	if err := withShortLock(ctx, pool, fmt.Sprintf(`ALTER TABLE %[1]s DROP CONSTRAINT IF EXISTS %[2]s,
ADD CONSTRAINT %[2]s CHECK (uuid IS NOT NULL) NOT VALID`, table.quoted(), constraint)); err != nil {
		return fmt.Errorf("add the constraint: %w", err)
	}
	if err := withShortLock(ctx, pool, fmt.Sprintf(`ALTER TABLE %s VALIDATE CONSTRAINT %s`, table.quoted(), constraint)); err != nil {
		return fmt.Errorf("validate the constraint: %w", err)
	}
	if err := withShortLock(ctx, pool,
		fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN uuid SET NOT NULL`, table.quoted()),
		fmt.Sprintf(`ALTER TABLE %s DROP CONSTRAINT %s`, table.quoted(), constraint)); err != nil {
		return fmt.Errorf("set not null: %w", err)
	}
	return nil
}

func buildUniqueIndex(ctx context.Context, pool *pgxpool.Pool, table objectTable) error {
	index := table.table + "_guid_key"
	// A build that failed leaves an invalid index of the same name.
	if _, err := pool.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+pgx.Identifier{table.schema, index}.Sanitize()); err != nil {
		return err
	}
	_, err := pool.Exec(ctx, fmt.Sprintf("CREATE UNIQUE INDEX CONCURRENTLY %s ON %s (uuid)",
		pgx.Identifier{index}.Sanitize(), table.quoted()))
	return err
}

/* ── the scan ──────────────────────────────────────────────────────────── */

// scan reads the GUID of every object into a temporary table, one project per
// statement: one transaction over all projects would need a lock on thousands
// of tables at once.
func scan(ctx context.Context, pool *pgxpool.Pool, tables []objectTable) (Report, error) {
	report := Report{Objects: map[string]int64{}, Duplicates: []Duplicate{}, Unenforced: []string{}}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return report, fmt.Errorf("guids: acquire a connection: %w", err)
	}
	defer conn.Release()
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), `DROP TABLE IF EXISTS pg_temp.guid_scan`) }()
	if _, err := conn.Exec(ctx, `
DROP TABLE IF EXISTS pg_temp.guid_scan;
CREATE TEMP TABLE guid_scan (guid uuid, kind text NOT NULL, project_id bigint NOT NULL, id bigint NOT NULL, created timestamptz)`); err != nil {
		return report, fmt.Errorf("guids: create the scan table: %w", err)
	}
	for start := 0; start < len(tables); {
		end := start
		var selects []string
		for ; end < len(tables) && tables[end].projectID == tables[start].projectID; end++ {
			table := tables[end]
			if !table.present || !table.notNull || !table.unique {
				report.Unenforced = append(report.Unenforced, table.name())
			}
			guid, created, project := "uuid", "NULL::timestamptz", fmt.Sprint(table.projectID)
			if !table.present {
				guid = "NULL::uuid"
			}
			if table.created {
				created = "created_at::timestamptz"
			}
			switch table.kind {
			case KindProject:
				project = "id"
			case KindTeam:
				project = "project_id"
			}
			selects = append(selects, fmt.Sprintf("SELECT %s, '%s', %s, id, %s FROM %s", guid, table.kind, project, created, table.quoted()))
		}
		if _, err := conn.Exec(ctx, "INSERT INTO pg_temp.guid_scan "+strings.Join(selects, " UNION ALL ")); err != nil {
			return report, fmt.Errorf("guids: read the objects of %s: %w", tables[start].schema, err)
		}
		start = end
	}

	rows, err := conn.Query(ctx, `SELECT kind, count(*), count(*) FILTER (WHERE guid IS NULL) FROM pg_temp.guid_scan GROUP BY kind`)
	if err != nil {
		return report, fmt.Errorf("guids: count the objects: %w", err)
	}
	var (
		kind           string
		count, missing int64
	)
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count, &missing}, func() error {
		report.Objects[kind] = count
		report.Missing += missing
		return nil
	}); err != nil {
		return report, fmt.Errorf("guids: count the objects: %w", err)
	}

	rows, err = conn.Query(ctx, `
SELECT s.guid::text, s.kind, s.project_id, s.id, COALESCE(s.created, 'infinity') = 'infinity', COALESCE(NULLIF(s.created, 'infinity'), now())
  FROM pg_temp.guid_scan AS s
  JOIN (SELECT guid FROM pg_temp.guid_scan WHERE guid IS NOT NULL GROUP BY guid HAVING count(*) > 1) AS twice USING (guid)
 ORDER BY s.guid, COALESCE(s.created, 'infinity'), s.project_id, s.id`)
	if err != nil {
		return report, fmt.Errorf("guids: find shared GUIDs: %w", err)
	}
	var (
		guid    string
		object  Object
		unknown bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&guid, &object.Kind, &object.ProjectID, &object.ID, &unknown, &object.created}, func() error {
		if n := len(report.Duplicates); n == 0 || report.Duplicates[n-1].GUID != guid {
			report.Duplicates = append(report.Duplicates, Duplicate{GUID: guid})
		}
		last := &report.Duplicates[len(report.Duplicates)-1]
		last.Objects = append(last.Objects, object)
		return nil
	}); err != nil {
		return report, fmt.Errorf("guids: find shared GUIDs: %w", err)
	}
	return report, nil
}

/* ── shared GUIDs ──────────────────────────────────────────────────────── */

// settle gives a new GUID to each object that shares one and for which nothing
// stores it. When nothing stores it for any of them, the oldest keeps it. It
// returns the objects that still share the GUID, or nil.
//
// A project and a team are never changed here: their GUIDs come from the
// migration or from the default, so a shared one is not a copied column.
func settle(ctx context.Context, pool *pgxpool.Pool, duplicate Duplicate, logger *slog.Logger) (*Duplicate, error) {
	keep := []Object{}
	free := []Object{}
	for _, object := range duplicate.Objects {
		held, err := stored(ctx, pool, object, duplicate.GUID)
		if err != nil {
			return nil, err
		}
		object.Stored = held
		if held || object.Kind == KindProject || object.Kind == KindTeam {
			keep = append(keep, object)
		} else {
			free = append(free, object)
		}
	}
	if len(keep) == 0 {
		keep, free = free[:1], free[1:] // oldest first (scan)
	}
	for _, object := range free {
		renewed, err := renew(ctx, pool, object, duplicate.GUID)
		if err != nil {
			return nil, err
		}
		logger.InfoContext(ctx, "guids: a copied GUID was replaced", "kind", object.Kind, "project_id", object.ProjectID,
			"id", object.ID, "old", duplicate.GUID, "new", renewed)
	}
	if len(keep) > 1 {
		return &Duplicate{GUID: duplicate.GUID, Objects: keep}, nil
	}
	return nil, nil
}

func renew(ctx context.Context, pool *pgxpool.Pool, object Object, guid string) (string, error) {
	schema, err := tenantschema.QuoteInt(object.ProjectID)
	if err != nil {
		return "", err
	}
	for table, kind := range tenantTables {
		if kind != object.Kind {
			continue
		}
		var renewed string
		err := pool.QueryRow(ctx, fmt.Sprintf(`UPDATE %s.%s SET uuid = gen_random_uuid() WHERE id = $1 AND uuid = $2::uuid RETURNING uuid::text`,
			schema, table), object.ID, guid).Scan(&renewed)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil // deleted since the scan
		}
		if err != nil {
			return "", fmt.Errorf("guids: replace the GUID of %s %d in project %d: %w", object.Kind, object.ID, object.ProjectID, err)
		}
		return renewed, nil
	}
	return "", fmt.Errorf("guids: unknown kind %q", object.Kind)
}

// referenceTimeout bounds the search of one column.
const referenceTimeout = time.Minute

// projectColumns are the columns by which a shared table names the project a
// row belongs to.
var projectColumns = []string{"project_id", "resource_project_id", "projection_project_id", "tenant_project_id"}

// stored reports whether a value outside the object's own `uuid` column holds
// the GUID for this object. It reads every uuid, text and JSON column of the
// project's schema, and of the shared schemas for the rows of the project. A
// shared table that names no project counts for every project. It answers true
// when a search does not finish in time: a GUID that may be stored is kept.
func stored(ctx context.Context, pool *pgxpool.Pool, object Object, guid string) (bool, error) {
	schema, err := tenantschema.Name(fmt.Sprint(object.ProjectID))
	if err != nil {
		return false, err
	}
	rows, err := pool.Query(ctx, `
SELECT n.nspname, c.relname, a.attname, a.atttypid = 'uuid'::regtype,
       ARRAY(SELECT p.attname::text FROM pg_attribute AS p
              WHERE p.attrelid = c.oid AND p.attname = ANY($2::text[]) AND p.attnum > 0 AND NOT p.attisdropped)
  FROM pg_class AS c
  JOIN pg_namespace AS n ON n.oid = c.relnamespace
  JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
   AND (n.nspname = $1 OR (NOT (`+tenantschema.SQLIsSchema("n.nspname")+`) AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'))
   AND a.atttypid = ANY(ARRAY['uuid', 'uuid[]', 'text', 'text[]', 'varchar', 'varchar[]', 'json', 'jsonb']::regtype[])
   AND NOT (a.attname = 'uuid' AND (c.relname = ANY($3::text[]) OR (n.nspname, c.relname) IN (('centry', 'project'), ('elitea_chat', 'agent_teams'))))
   AND (n.nspname, c.relname) NOT IN (('elitea_runtime', 'guid_check'), ('elitea_storage', 'guid_projects'), ('elitea_storage', 'guid_copies'))
 ORDER BY n.nspname <> $1, c.relname, a.attnum`, schema, projectColumns, tableNames())
	if err != nil {
		return false, fmt.Errorf("guids: list the columns: %w", err)
	}
	type column struct {
		schema, table, name string
		native              bool
		projects            []string
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (column, error) {
		var c column
		err := row.Scan(&c.schema, &c.table, &c.name, &c.native, &c.projects)
		return c, err
	})
	if err != nil {
		return false, fmt.Errorf("guids: list the columns: %w", err)
	}
	for _, c := range columns {
		name := pgx.Identifier{c.name}.Sanitize()
		where := fmt.Sprintf("strpos(lower(%s::text), $1) > 0", name)
		if c.native {
			where = name + " = $1::text::uuid"
		}
		if c.schema != schema && len(c.projects) > 0 {
			var owned []string
			for _, project := range c.projects {
				owned = append(owned, fmt.Sprintf("%s::text = '%d'", pgx.Identifier{project}.Sanitize(), object.ProjectID))
			}
			where = "(" + strings.Join(owned, " OR ") + ") AND " + where
		}
		found := false
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", referenceTimeout.Milliseconds())); err != nil {
				return err
			}
			return tx.QueryRow(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE %s)",
				pgx.Identifier{c.schema, c.table}.Sanitize(), where), guid).Scan(&found)
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "57014" {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("guids: search %s.%s.%s: %w", c.schema, c.table, c.name, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

func tableNames() []string {
	names := make([]string, 0, len(tenantTables))
	for name := range tenantTables {
		names = append(names, name)
	}
	return names
}
