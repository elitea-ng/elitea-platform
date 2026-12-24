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
	if env.Options.MappingFile == "" {
		return nil, nil
	}
	path := env.Options.MappingFile
	return []Unit{{Key: "file", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return writeMapping(ctx, tx, path)
	}}}, nil
}

// MappingHeader is the first line of the file.
//
// old_digest and new_digest are the definition digest of the object before and
// after the switch, in hexadecimal. They are set for the objects whose digest the
// run computed again (a version that a release or a binding pins, a version of a
// listing) and empty for every other row.
var MappingHeader = []string{"kind", "project_number", "old_number", "guid", "old_digest", "new_digest"}

// writeMapping writes the file and a file of its SHA-256 beside it. Both are
// written to a temporary name and moved, so a run that is killed in the middle
// leaves no half file; the next run writes the same bytes again.
func writeMapping(ctx context.Context, tx pgx.Tx, path string) (map[string]any, error) {
	// One digest per object: rows that pin the same version carry the same digest.
	moves := `(SELECT NULL::text AS kind, NULL::uuid AS guid, NULL::bytea AS old_digest, NULL::bytea AS new_digest WHERE false)`
	if exists, err := tableExists(ctx, tx, digestMovesTable); err != nil {
		return nil, err
	} else if exists {
		moves = `(SELECT DISTINCT ON (kind, guid) kind, guid, old_digest, new_digest FROM ` + digestMovesTable + ` ORDER BY kind, guid, (source = '` + releasesTable + `') DESC, source, row_key)`
	}
	rows, err := tx.Query(ctx, `SELECT m.kind, m.project_id, m.old_id, m.guid::text, COALESCE(encode(d.old_digest, 'hex'), ''), COALESCE(encode(d.new_digest, 'hex'), '')
  FROM elitea_switch.guid_map AS m LEFT JOIN `+moves+` AS d ON d.kind = m.kind AND d.guid = m.guid
 ORDER BY m.kind, m.project_id, m.old_id`)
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
	writer := csv.NewWriter(io.MultiWriter(temp, hash))
	if err := writer.Write(MappingHeader); err != nil {
		return nil, err
	}
	count := 0
	for rows.Next() {
		var kind, guid, oldDigest, newDigest string
		var project, old int64
		if err := rows.Scan(&kind, &project, &old, &guid, &oldDigest, &newDigest); err != nil {
			return nil, err
		}
		if err := writer.Write([]string{kind, fmt.Sprint(project), fmt.Sprint(old), guid, oldDigest, newDigest}); err != nil {
			return nil, err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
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
			`DROP TABLE IF EXISTS elitea_switch.guid_map, elitea_switch.scope_snapshot, elitea_switch.saved, elitea_switch.marketplace_digest, elitea_switch.digest_moves`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return nil, fmt.Errorf("%s: %w", statement, err)
			}
		}
		return map[string]any{"dropped": []string{"guid_map", "scope_snapshot", "saved", "guid_of", "guids_of", "scope_via", "digest_moves"}}, nil
	}}}, nil
}
