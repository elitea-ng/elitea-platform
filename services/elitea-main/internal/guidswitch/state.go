package guidswitch

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StateSchema holds everything the command keeps in the database. It is created
// by the command and not by a migration, and the comparison with a fresh install
// leaves it out.
const StateSchema = "elitea_switch"

// ErrListChanged refuses a run that was started with another list.
var ErrListChanged = errors.New("guidswitch: the switch was started with another id list; it cannot continue with this one")

const stateDDL = `
CREATE SCHEMA IF NOT EXISTS elitea_switch;
CREATE TABLE IF NOT EXISTS elitea_switch.run (
    only_row    boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    list_sha256 text NOT NULL,
    started_at  timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE IF NOT EXISTS elitea_switch.progress (
    step        text NOT NULL,
    unit        text NOT NULL,
    finished_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    detail      jsonb NOT NULL DEFAULT '{}'::jsonb,
    PRIMARY KEY (step, unit)
);
CREATE TABLE IF NOT EXISTS elitea_switch.guid_map (
    kind       text   NOT NULL,
    project_id bigint NOT NULL,
    old_id     bigint NOT NULL,
    guid       uuid   NOT NULL,
    PRIMARY KEY (kind, project_id, old_id)
);
-- A run of an earlier build made the column unique; a listing version shares the
-- GUID of its twin, so the constraint goes (the partial index below replaces it).
ALTER TABLE elitea_switch.guid_map DROP CONSTRAINT IF EXISTS guid_map_guid_key;
-- One GUID for one object. The versions of listings share the GUID of the twin
-- they stand for (marketplace.go).
CREATE UNIQUE INDEX IF NOT EXISTS guid_map_guid ON elitea_switch.guid_map (guid) WHERE kind <> 'listing_version';
-- The project of a row that has no project column, read before the first column
-- is converted (ScopeVia).
CREATE TABLE IF NOT EXISTS elitea_switch.scope_snapshot (
    name    text   NOT NULL,
    k       text   NOT NULL,
    project bigint NOT NULL,
    PRIMARY KEY (name, k)
);
CREATE TABLE IF NOT EXISTS elitea_switch.saved (
    id          bigserial PRIMARY KEY,
    rank        int    NOT NULL,
    kind        text   NOT NULL,
    schema_name text   NOT NULL,
    table_name  text   NOT NULL,
    name        text   NOT NULL,
    ddl         text   NOT NULL,
    cross_schema boolean NOT NULL DEFAULT false,
    restored_at timestamptz,
    error       text,
    UNIQUE (kind, schema_name, table_name, name)
);
CREATE OR REPLACE FUNCTION elitea_switch.guid_of(kind text, project bigint, old bigint) RETURNS uuid
LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT guid FROM elitea_switch.guid_map WHERE kind = $1 AND project_id = $2 AND old_id = $3
$$;
CREATE OR REPLACE FUNCTION elitea_switch.guids_of(kind text, project bigint, old bigint[]) RETURNS uuid[]
LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT CASE WHEN $3 IS NULL THEN NULL ELSE COALESCE(array_agg(m.guid ORDER BY u.ord), '{}'::uuid[]) END
      FROM unnest($3) WITH ORDINALITY AS u(old_id, ord)
      JOIN elitea_switch.guid_map AS m ON m.kind = $1 AND m.old_id = u.old_id
       AND m.project_id = CASE WHEN $1 = 'project' THEN u.old_id ELSE $2 END
$$;
CREATE OR REPLACE FUNCTION elitea_switch.scope_via(name text, k text) RETURNS bigint
LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT project FROM elitea_switch.scope_snapshot WHERE name = $1 AND k = $2
$$;
`

// ErrNoMappingFile refuses a run that has nowhere to write the old numbers.
var ErrNoMappingFile = errors.New("guidswitch: no file for the old numbers and the GUIDs was named; the numbers are gone when the run ends. Give -mapping-file, or say that nobody needs them")

// ensureState creates the state tables and records the list. A run that exists
// must have started with the same list.
func ensureState(ctx context.Context, pool *pgxpool.Pool, listHash string) error {
	if _, err := pool.Exec(ctx, stateDDL+lookupDDL); err != nil {
		return fmt.Errorf("guidswitch: create the state tables: %w", err)
	}
	var have string
	err := pool.QueryRow(ctx, `
INSERT INTO elitea_switch.run (list_sha256) VALUES ($1)
ON CONFLICT (only_row) DO UPDATE SET only_row = true RETURNING list_sha256`, listHash).Scan(&have)
	if err != nil {
		return fmt.Errorf("guidswitch: record the run: %w", err)
	}
	if have != listHash {
		return ErrListChanged
	}
	return nil
}

// Started says whether a unit of this command was finished before, so that the
// database is partly converted and a run goes on instead of starting.
func Started(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var has bool
	err := pool.QueryRow(ctx, `SELECT to_regclass('elitea_switch.progress') IS NOT NULL`).Scan(&has)
	if err != nil || !has {
		return false, err
	}
	err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_switch.progress)`).Scan(&has)
	return has, err
}

// Finished says that the whole switch ran to its last step. The helper tables are
// gone then, and a second run has nothing to do.
func Finished(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var has bool
	err := pool.QueryRow(ctx, `SELECT to_regclass('elitea_switch.progress') IS NOT NULL`).Scan(&has)
	if err != nil || !has {
		return false, err
	}
	err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_switch.progress WHERE step = $1 AND unit = $2)`, cleanupStepName, cleanupUnit).Scan(&has)
	return has, err
}

func done(ctx context.Context, pool *pgxpool.Pool, step string) (map[string]bool, error) {
	rows, err := pool.Query(ctx, `SELECT unit FROM elitea_switch.progress WHERE step = $1`, step)
	if err != nil {
		return nil, err
	}
	units, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	finished := make(map[string]bool, len(units))
	for _, unit := range units {
		finished[unit] = true
	}
	return finished, nil
}

// Progress is one finished unit.
type Progress struct {
	Step, Unit string
	Detail     map[string]any
}

// ReadProgress lists the finished units, for tests and for the command output.
func ReadProgress(ctx context.Context, pool *pgxpool.Pool) ([]Progress, error) {
	rows, err := pool.Query(ctx, `SELECT step, unit, detail FROM elitea_switch.progress ORDER BY finished_at, step, unit`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Progress, error) {
		var p Progress
		err := row.Scan(&p.Step, &p.Unit, &p.Detail)
		return p, err
	})
}

// StepDuration is the time that the units of one step ran, summed, and the time of
// the longest one.
type StepDuration struct {
	Step    string
	Units   int
	TotalMS int64
	MaxMS   int64
	MaxUnit string
}

// Durations reads the duration_ms that every unit recorded, for the window table
// of the upgrade. A step whose units ran in parallel has a total larger than its
// wall time; the table says so.
func Durations(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}) ([]StepDuration, error) {
	rows, err := db.Query(ctx, `
SELECT step, count(*), COALESCE(sum((detail ->> 'duration_ms')::bigint), 0), COALESCE(max((detail ->> 'duration_ms')::bigint), 0),
       COALESCE((array_agg(unit ORDER BY (detail ->> 'duration_ms')::bigint DESC NULLS LAST))[1], '')
  FROM elitea_switch.progress GROUP BY step ORDER BY min(finished_at), step`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StepDuration, error) {
		var d StepDuration
		err := r.Scan(&d.Step, &d.Units, &d.TotalMS, &d.MaxMS, &d.MaxUnit)
		return d, err
	})
}
