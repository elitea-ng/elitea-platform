package guidswitch

// The databases of the services that keep their tables apart (ADR-0068, the
// content of DeepWiki and Inventory).
//
// DeepWiki and Inventory own their tables and their migrations. By default the
// tables are in the main database, and then the lines of the list that carry a
// provider (Entry.Provider) are converted with all the others, in the same run:
// a wiki or a graph keeps every row, with the GUID of its project and toolkit.
// No text is embedded again, because nothing that costs a model call is deleted.
//
// A deployment can give a service a database of its own. The map of numbers to
// GUIDs lives in the main database, so the run cannot convert that database in
// place. ProviderStep gives the rows of the map that the tables need (the
// projects and the toolkits) to ConvertProvider, which runs the steps of this
// package on the other database: it keeps the map in a table of its own, takes
// the definitions that name a moving column away and puts them back, converts
// each table in one transaction with its record of progress, and verifies. A rule
// of the list (on_deleted) decides what happens to a row whose project or toolkit
// is gone, as in the main database. The tables of the service are the same ones,
// so the result is the same as in the main database.
//
// The helper tables stay in the service database until the end of the run and go
// with the last step, as in the main database. A run that stops goes on from the
// finished units.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MapRow is one row of the map of numbers to GUIDs: the project (for the kind
// project, the project itself), the number and the GUID.
type MapRow struct {
	Kind    string
	Project int64
	Old     int64
	GUID    uuid.UUID
}

// providerKinds are the kinds of object that the tables of the services hold.
var providerKinds = []string{KindProject, KindToolkit, KindUser, KindGroup}

// ReadProviderMap reads the rows of the map that the tables of a service need.
func ReadProviderMap(ctx context.Context, tx pgx.Tx) ([]MapRow, error) {
	rows, err := tx.Query(ctx, `SELECT kind, project_id, old_id, guid FROM elitea_switch.guid_map WHERE kind = ANY ($1) ORDER BY kind, project_id, old_id`, providerKinds)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read the map for the services: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (MapRow, error) {
		var m MapRow
		err := r.Scan(&m.Kind, &m.Project, &m.Old, &m.GUID)
		return m, err
	})
}

// providerList is the part of the list that belongs to one service, as the
// converter reads it, and the hash of it that the run records.
func providerList(rawList []byte, provider string) ([]Entry, string, error) {
	entries, err := LoadList(rawList)
	if err != nil {
		return nil, "", err
	}
	var own []Entry
	for _, e := range entries {
		if e.Provider == provider {
			own = append(own, e)
		}
	}
	raw, err := json.Marshal(own)
	if err != nil {
		return nil, "", err
	}
	return own, ListHash(raw), nil
}

// providerTablesPresent says whether the database has any table of the lines.
func providerTablesPresent(ctx context.Context, pool *pgxpool.Pool, entries []Entry) (bool, error) {
	for _, e := range entries {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, qualifiedName(e.Table)).Scan(&exists); err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

// qualifiedName quotes "schema.table".
func qualifiedName(table string) string {
	schema, name, ok := cutSchema(table)
	if !ok {
		return pgx.Identifier{table}.Sanitize()
	}
	return pgx.Identifier{schema, name}.Sanitize()
}

// CheckProvider reads the database of a service and says what stands in the way of
// its conversion, without changing it. A database without any table of the service
// has nothing in the way.
func CheckProvider(ctx context.Context, pool *pgxpool.Pool, provider string, rawList []byte, rules Rules) ([]Finding, error) {
	entries, _, err := providerList(rawList, provider)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if present, err := providerTablesPresent(ctx, pool, entries); err != nil || !present {
		return nil, err
	}
	_, report, err := BuildPlan(ctx, pool, entries, rules)
	if err != nil {
		return nil, err
	}
	return report.Problems, nil
}

// VerifyProvider says what is wrong with the database of a service after its
// conversion, as lines of text: a listed column that is not a GUID type, a number
// left in a text column, a definition that did not come back. Nothing is wrong
// when it returns no line. A database without a table of the service has none.
func VerifyProvider(ctx context.Context, pool *pgxpool.Pool, provider string, rawList []byte, rules Rules) ([]string, error) {
	entries, _, err := providerList(rawList, provider)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if present, err := providerTablesPresent(ctx, pool, entries); err != nil || !present {
		return nil, err
	}
	plan, report, err := BuildPlan(ctx, pool, entries, rules)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, p := range report.Problems {
		problems = append(problems, p.Column+": "+p.Problem)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	shared, err := verifySharedTables(ctx, tx, plan.Shared)
	if err != nil {
		return nil, err
	}
	problems = append(problems, shared...)
	if exists, err := tableExists(ctx, tx, "elitea_switch.saved"); err != nil {
		return nil, err
	} else if exists {
		var left int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM elitea_switch.saved WHERE restored_at IS NULL`).Scan(&left); err != nil {
			return nil, err
		}
		if left > 0 {
			problems = append(problems, fmt.Sprintf("%d definitions that were taken away for the conversion are not back", left))
		}
	}
	return problems, nil
}

// ConvertProvider converts the tables of one service in the database of that
// service. map holds the projects and the toolkits of the main database. It
// returns the counts for the record of the unit. A database without a table of
// the service, and one that was converted before, are left alone.
func ConvertProvider(ctx context.Context, pool *pgxpool.Pool, provider string, rawList []byte, mapRows []MapRow, options Options) (map[string]any, error) {
	detail := map[string]any{}
	entries, hash, err := providerList(rawList, provider)
	if err != nil {
		return nil, err
	}
	if options.Log == nil {
		options.Log = slog.Default()
	}
	if len(entries) == 0 {
		detail["tables"] = 0
		return detail, nil
	}
	if present, err := providerTablesPresent(ctx, pool, entries); err != nil {
		return nil, err
	} else if !present {
		// The service has not made its tables yet. Its migration makes them with GUID
		// columns from the start.
		detail["tables"] = 0
		return detail, nil
	}
	if finished, err := Finished(ctx, pool); err != nil {
		return nil, err
	} else if finished {
		if err := sameList(ctx, pool, hash); err != nil {
			return nil, err
		}
		detail["finished before"] = true
		return detail, nil
	}
	options.BeforeCommit = nil
	options.Before, options.After, options.Last = nil, nil, nil
	if options.Parallel <= 0 {
		options.Parallel = defaultWorkers
	}
	plan, report, err := BuildPlan(ctx, pool, entries, options.Rules)
	if err != nil {
		return nil, err
	}
	if !report.OK() {
		return nil, fmt.Errorf("guidswitch: the tables of %s cannot be converted (%d problems, the first is %s: %s): %w",
			provider, len(report.Problems), report.Problems[0].Column, report.Problems[0].Problem, ErrBlocked)
	}
	lock, err := acquireLock(ctx, pool, options.LockWait)
	if err != nil {
		return nil, err
	}
	defer lock()
	if err := ensureState(ctx, pool, hash); err != nil {
		return nil, err
	}
	if err := seedProviderMap(ctx, pool, mapRows); err != nil {
		return nil, err
	}
	env := &Env{Pool: pool, Plan: plan, Options: options, Log: options.Log}
	for _, step := range []Step{dropStep{}, convertStep{}, restoreStep{}, verifyStep{}, cleanupStep{}} {
		if err := runStep(ctx, env, step); err != nil {
			return nil, fmt.Errorf("convert the tables of %s, step %s: %w", provider, step.Name(), err)
		}
	}
	progress, err := ReadProgress(ctx, pool)
	if err != nil {
		return nil, err
	}
	for _, p := range progress {
		if p.Step != (convertStep{}).Name() {
			continue
		}
		for k, v := range p.Detail {
			if k != "duration_ms" {
				detail[p.Unit+" "+k] = v
			}
		}
	}
	detail["tables"] = len(plan.Shared)
	return detail, nil
}

// seedProviderMap puts the rows of the map into the table of the service database.
// Rows that are there are left (a run that goes on).
func seedProviderMap(ctx context.Context, pool *pgxpool.Pool, rows []MapRow) error {
	const batch = 5000
	for start := 0; start < len(rows); start += batch {
		end := min(start+batch, len(rows))
		var kinds []string
		var projects, olds []int64
		var guids []uuid.UUID
		for _, r := range rows[start:end] {
			kinds, projects, olds, guids = append(kinds, r.Kind), append(projects, r.Project), append(olds, r.Old), append(guids, r.GUID)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT * FROM unnest($1::text[], $2::bigint[], $3::bigint[], $4::uuid[]) ON CONFLICT DO NOTHING`, kinds, projects, olds, guids); err != nil {
			return fmt.Errorf("guidswitch: put the map into the database of the service: %w", err)
		}
	}
	return nil
}

// ProviderStep converts the databases that the services keep apart. It is a step of
// Options.After: it reads the map while the map still exists. A service whose
// tables are in the main database is not in the pools; the list converts them.
type ProviderStep struct {
	// Pools are the databases of the services by the name of the service
	// (ProviderDeepWiki, ProviderInventory).
	Pools map[string]*pgxpool.Pool
	// List is the raw list.
	List []byte
}

// Name is the name of the step in the record.
func (ProviderStep) Name() string { return "providers" }

// Units makes one unit for each service database.
func (s ProviderStep) Units(_ context.Context, env *Env) ([]Unit, error) {
	var names []string
	for name := range s.Pools {
		names = append(names, name)
	}
	sort.Strings(names)
	var units []Unit
	for _, name := range names {
		pool := s.Pools[name]
		options := env.Options
		units = append(units, Unit{Key: name, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			rows, err := ReadProviderMap(ctx, tx)
			if err != nil {
				return nil, err
			}
			return ConvertProvider(ctx, pool, name, s.List, rows, options)
		}})
	}
	return units, nil
}
