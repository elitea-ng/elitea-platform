package guidswitch

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	cleanupStepName = "cleanup"
	cleanupUnit     = "helpers"
)

/* ── export: the old numbers and the GUIDs ─────────────────────────────── */

// exportStep writes the number-to-GUID file for auditors (decision 10 of the
// ADR). The product never reads it. It runs after every plug-in step and before
// the helper tables go, because the numbers are in nothing else after that.
type exportStep struct{}

func (exportStep) Name() string { return "export" }

func (exportStep) Units(_ context.Context, env *Env) ([]Unit, error) {
	var units []Unit
	if env.Options.MappingTable {
		options := env.Options
		units = append(units, Unit{Key: mappingTableUnit, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return writeMappingTable(ctx, tx, options.RunID, options.MappingTableRevoke)
		}})
	}
	if path := env.Options.MappingFile; path != "" {
		units = append(units, Unit{Key: mappingFileUnit, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return writeMapping(ctx, tx, path)
		}})
	}
	return units, nil
}

// The units of the export step. MappingSHA256 reads the record of either.
const (
	mappingFileUnit  = "file"
	mappingTableUnit = "table"
)

// The table that keeps the mapping of old numbers to GUIDs in the converted
// database (ADR-0068, Amendment 2). The names are chosen so that none of the
// patterns of the numeric-id gate matches them.
const (
	MappingSchema = "elitea_audit"
	MappingTable  = "guid_number_map"
	// MappingQualified is the table with its schema.
	MappingQualified = MappingSchema + "." + MappingTable
)

// MappingHeader is the first line of the file.
//
// old_digest and new_digest are the definition digest of the object before and
// after the switch, in hexadecimal. They are set for the objects whose digest the
// run computed again (a version that a release or a binding pins, a version of a
// listing) and empty for every other row.
var MappingHeader = []string{"kind", "project_number", "old_number", "guid", "old_digest", "new_digest"}

// mappingSQL reads the map with the digest of the objects whose digest was
// computed again. One digest per object: rows that pin the same version carry
// the same digest.
func mappingSQL(ctx context.Context, tx pgx.Tx) (string, error) {
	moves := `(SELECT NULL::text AS kind, NULL::uuid AS guid, NULL::bytea AS old_digest, NULL::bytea AS new_digest WHERE false)`
	if exists, err := tableExists(ctx, tx, digestMovesTable); err != nil {
		return "", err
	} else if exists {
		moves = `(SELECT DISTINCT ON (kind, guid) kind, guid, old_digest, new_digest FROM ` + digestMovesTable + ` ORDER BY kind, guid, (source = '` + releasesTable + `') DESC, source, row_key)`
	}
	return `SELECT m.kind, m.project_id, m.old_id, m.guid::text, COALESCE(encode(d.old_digest, 'hex'), ''), COALESCE(encode(d.new_digest, 'hex'), '')
  FROM elitea_switch.guid_map AS m LEFT JOIN ` + moves + ` AS d ON d.kind = m.kind AND d.guid = m.guid
 ORDER BY m.kind, m.project_id, m.old_id`, nil
}

// writeCSV writes the header and every row of a mapping query, and returns the
// number of rows. The file and the SHA-256 of the table are made by this one
// function, so the hash in the closing events is the hash of the file that the
// export command writes.
func writeCSV(w io.Writer, rows pgx.Rows) (int, error) {
	writer := csv.NewWriter(w)
	if err := writer.Write(MappingHeader); err != nil {
		return 0, err
	}
	count := 0
	for rows.Next() {
		var kind, guid, oldDigest, newDigest string
		var project, old int64
		if err := rows.Scan(&kind, &project, &old, &guid, &oldDigest, &newDigest); err != nil {
			return 0, err
		}
		if err := writer.Write([]string{kind, fmt.Sprint(project), fmt.Sprint(old), guid, oldDigest, newDigest}); err != nil {
			return 0, err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	writer.Flush()
	return count, writer.Error()
}

// writeMapping writes the file and a file of its SHA-256 beside it. Both are
// written to a temporary name and moved, so a run that is killed in the middle
// leaves no half file; the next run writes the same bytes again.
func writeMapping(ctx context.Context, tx pgx.Tx, path string) (map[string]any, error) {
	query, err := mappingSQL(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read the map: %w", err)
	}
	defer rows.Close()
	temp, err := os.CreateTemp(filepath.Dir(path), ".guid-mapping-*")
	if err != nil {
		return nil, fmt.Errorf("create the file for the numbers: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	hash := sha256.New()
	count, err := writeCSV(io.MultiWriter(temp, hash), rows)
	if err != nil {
		return nil, err
	}
	if err := temp.Sync(); err != nil {
		return nil, err
	}
	if err := temp.Close(); err != nil {
		return nil, err
	}
	if err := os.Chmod(temp.Name(), 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return nil, fmt.Errorf("move the file of numbers into place: %w", err)
	}
	sum := hex.EncodeToString(hash.Sum(nil))
	if err := writeSumFile(path, sum); err != nil {
		return nil, err
	}
	return map[string]any{"file": path, "rows": count, "sha256": sum}, nil
}

// writeMappingTable keeps the mapping in the converted database, in a table that
// only the owner role can read. The old numbers exist nowhere else after the
// helper tables go, and the closing events of the old audit chains hold the
// SHA-256 of this table, so it is part of every backup of the database. The
// table is made with no right for anyone but its owner: PUBLIC and the roles
// that the command is given (the app, gateway and scheduler roles, whose default
// privileges would otherwise give them rights on a new table) lose every right in
// the same transaction that fills it.
func writeMappingTable(ctx context.Context, tx pgx.Tx, runID string, revoke []string) (map[string]any, error) {
	for _, statement := range []string{
		`CREATE SCHEMA IF NOT EXISTS ` + MappingSchema,
		`CREATE TABLE IF NOT EXISTS ` + MappingQualified + ` (
    kind               text   NOT NULL,
    old_project_number bigint NOT NULL,
    old_number         bigint NOT NULL,
    guid               uuid   NOT NULL,
    old_digest         bytea,
    new_digest         bytea,
    run_id             text   NOT NULL,
    PRIMARY KEY (kind, old_project_number, old_number))`,
		`COMMENT ON TABLE ` + MappingQualified + ` IS 'ADR-0068: the old number of every object that moved to a GUID. Only the owner role writes it; the server role reads it, to find the number of a project (decision 5). The closing events of the old audit chains hold the SHA-256 of its rows.'`,
		`TRUNCATE ` + MappingQualified,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("make the mapping table: %w", err)
		}
	}
	if err := RevokeMappingTable(ctx, tx, revoke); err != nil {
		return nil, err
	}
	query, err := mappingSQL(ctx, tx)
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO `+MappingQualified+` (kind, old_project_number, old_number, guid, old_digest, new_digest, run_id)
SELECT q.kind, q.project_id, q.old_id, q.guid::uuid, NULLIF(decode(q.old_digest, 'hex'), ''::bytea), NULLIF(decode(q.new_digest, 'hex'), ''::bytea), $1
  FROM (`+query+`) AS q (kind, project_id, old_id, guid, old_digest, new_digest)`, runID)
	if err != nil {
		return nil, fmt.Errorf("fill the mapping table: %w", err)
	}
	sum, rows, err := MappingTableSHA256(ctx, tx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"table": MappingQualified, "rows": rows, "inserted": tag.RowsAffected(), "sha256": sum}, nil
}

// RevokeMappingTable takes every right on the mapping table from PUBLIC and from
// each role in roles that exists, and then from every other role that the table's
// own list of rights shows (only the owner keeps a right). The command calls it after every migration,
// because the grants of the app roles (a function that runs on each migrate)
// cover every table that the owner owns. A database with no such table is left
// alone.
func RevokeMappingTable(ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, roles []string) error {
	var exists bool
	if err := db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, MappingQualified).Scan(&exists); err != nil || !exists {
		return err
	}
	if _, err := db.Exec(ctx, `REVOKE ALL ON TABLE `+MappingQualified+` FROM PUBLIC`); err != nil {
		return fmt.Errorf("take the rights on the mapping table from PUBLIC: %w", err)
	}
	for _, role := range roles {
		if role == "" {
			continue
		}
		var have bool
		if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&have); err != nil {
			return err
		}
		if !have {
			continue
		}
		if _, err := db.Exec(ctx, `REVOKE ALL ON TABLE `+MappingQualified+` FROM `+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("take the rights on the mapping table from a role: %w", err)
		}
	}
	// A role that nobody named can hold a right too: the default privileges of any
	// role of the deployment (a reporting role, a role of another team) cover a
	// new table of the owner. Read the table's own list of rights and take every
	// one that is not the owner's.
	var others []string
	if err := db.QueryRow(ctx, `
SELECT COALESCE(array_agg(DISTINCT r.rolname::text), '{}')
  FROM pg_class AS c
 CROSS JOIN LATERAL aclexplode(c.relacl) AS a
  JOIN pg_roles AS r ON r.oid = a.grantee
 WHERE c.oid = to_regclass($1) AND a.grantee <> c.relowner`, MappingQualified).Scan(&others); err != nil {
		return fmt.Errorf("read who holds a right on the mapping table: %w", err)
	}
	for _, role := range others {
		if _, err := db.Exec(ctx, `REVOKE ALL ON TABLE `+MappingQualified+` FROM `+pgx.Identifier{role}.Sanitize()); err != nil {
			return fmt.Errorf("take the rights on the mapping table from a role that was not named: %w", err)
		}
	}
	return nil
}

// GrantMappingTableRead gives one role the right to read the mapping table, and
// no other right. The server uses it for one question: what number did this
// project have before the switch? The legacy PgVector store named its database
// project_<number>, and a GUID cannot name it. The command calls it after
// RevokeMappingTable, which takes everything from everybody. A database with no
// such table, and a role that does not exist, are left alone.
func GrantMappingTableRead(ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, role string) error {
	if role == "" {
		return nil
	}
	var ready bool
	if err := db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL AND EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $2)`, MappingQualified, role).Scan(&ready); err != nil || !ready {
		return err
	}
	if _, err := db.Exec(ctx, `GRANT USAGE ON SCHEMA `+MappingSchema+` TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		return fmt.Errorf("let the server role reach the mapping table: %w", err)
	}
	if _, err := db.Exec(ctx, `GRANT SELECT ON TABLE `+MappingQualified+` TO `+pgx.Identifier{role}.Sanitize()); err != nil {
		return fmt.Errorf("let the server role read the mapping table: %w", err)
	}
	return nil
}

// rowsQuerier reads many rows: a pool, a connection or a transaction.
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// MappingTableSHA256 is the SHA-256 of the table as the file would hold it, and
// the number of rows.
func MappingTableSHA256(ctx context.Context, db rowsQuerier) (string, int, error) {
	hash := sha256.New()
	count, err := ExportMappingTable(ctx, db, hash)
	return hex.EncodeToString(hash.Sum(nil)), count, err
}

// ExportMappingTable writes the mapping table as the CSV that the file of the
// switch holds, and returns the number of rows. "elitea-migrate upgrade
// mapping-export" calls it; it is not part of the upgrade.
func ExportMappingTable(ctx context.Context, db rowsQuerier, w io.Writer) (int, error) {
	rows, err := db.Query(ctx, `SELECT kind, old_project_number, old_number, guid::text, COALESCE(encode(old_digest, 'hex'), ''), COALESCE(encode(new_digest, 'hex'), '')
  FROM `+MappingQualified+` ORDER BY kind, old_project_number, old_number`)
	if err != nil {
		return 0, fmt.Errorf("read the mapping table: %w", err)
	}
	defer rows.Close()
	return writeCSV(w, rows)
}

// SumPath is the file with the SHA-256 of a mapping file. It has the form that
// "sha256sum -c" reads.
func SumPath(path string) string { return path + ".sha256" }

func writeSumFile(path, sum string) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".guid-mapping-sum-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := fmt.Fprintf(temp, "%s  %s\n", sum, filepath.Base(path)); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(temp.Name(), SumPath(path))
}

/* ── cleanup ───────────────────────────────────────────────────────────── */

// cleanupStep drops the helper tables and functions. What stays is the record
// that the switch finished (elitea_switch.run and elitea_switch.progress): a
// second run reads it and does nothing.
type cleanupStep struct{}

func (cleanupStep) Name() string { return cleanupStepName }

func (cleanupStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: cleanupUnit, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		var unrestored int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM elitea_switch.saved WHERE restored_at IS NULL`).Scan(&unrestored); err != nil {
			return nil, err
		}
		if unrestored > 0 {
			return nil, fmt.Errorf("%w: %d definitions", ErrNotRestored, unrestored)
		}
		for _, statement := range []string{
			`DROP FUNCTION IF EXISTS elitea_switch.guid_of(text, bigint, bigint)`,
			`DROP FUNCTION IF EXISTS elitea_switch.guids_of(text, bigint, bigint[])`,
			`DROP FUNCTION IF EXISTS elitea_switch.scope_via(text, text)`,
			`DROP FUNCTION IF EXISTS elitea_switch.guids_in_table(bigint, text, text, bigint[])`,
			`DROP FUNCTION IF EXISTS elitea_switch.guid_in_table(bigint, text, text, bigint)`,
			`DROP TABLE IF EXISTS elitea_switch.guid_map, elitea_switch.scope_snapshot, elitea_switch.saved, elitea_switch.marketplace_digest, elitea_switch.digest_moves`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return nil, fmt.Errorf("%s: %w", statement, err)
			}
		}
		return map[string]any{"dropped": []string{"guid_map", "scope_snapshot", "saved", "guid_of", "guids_of", "scope_via", "digest_moves"}}, nil
	}}}, nil
}
