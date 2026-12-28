package guidswitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

// ErrDigestsNotSettled stops the switch: a digest was valid before the switch
// and no reader is given that could compute it again for the GUIDs. Leaving it
// would make a governed binding stop matching its agent, and every governed
// agent would need a new approval by two people (ADR-0068, section 9).
var ErrDigestsNotSettled = errors.New("guidswitch: a definition digest is valid and cannot be computed again for the GUIDs")

// ErrDigestLost stops the switch: a binding or release was valid, and its
// version cannot be read under the GUIDs. The row is named. Nothing is
// changed, and the run can go on after the cause is removed.
var ErrDigestLost = errors.New("guidswitch: a valid definition digest cannot be computed again")

// The tables whose rows hold a definition digest of a version (#1462).
const (
	bindingsTable = "elitea_identity.agent_identity_bindings"
	releasesTable = "elitea_lifecycle.application_releases"
	// releaseGuardTrigger refuses every change of the identity, definition,
	// digest and pins of a release. The step lifts it for the run and puts it
	// back as the last unit of the digest step.
	releaseGuardTrigger = "application_releases_immutable"
	digestAuditTable    = "elitea_switch.digest_audit"
)

// digestMovesTable keeps, for the mapping file, the digest a row had before the
// switch and the one the step computed. It is written in the transaction that
// changes the digest, and read by the export; the cleanup drops it.
const digestMovesTable = StateSchema + ".digest_moves"

// ensureDigestMoves makes the record. The steps that run before the conversion
// make it, one at a time: the units that write to it run at the same time, and
// two CREATE TABLE statements that run together can fail on the catalog.
func ensureDigestMoves(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+digestMovesTable+` (
    source text NOT NULL, row_key text NOT NULL, kind text NOT NULL, guid uuid NOT NULL,
    old_digest bytea NOT NULL, new_digest bytea NOT NULL, PRIMARY KEY (source, row_key))`); err != nil {
		return fmt.Errorf("guidswitch: create the record of moved digests: %w", err)
	}
	return nil
}

// recordDigestMove notes that the digest of the object (kind, guid) went from old
// to fresh. A second run that finds the digest already moved does not write over
// the first note: the first one holds the digest from before the switch.
func recordDigestMove(ctx context.Context, tx pgx.Tx, source, rowKey, kind, guid string, old, fresh []byte) error {
	if _, err := tx.Exec(ctx, `INSERT INTO `+digestMovesTable+` (source, row_key, kind, guid, old_digest, new_digest) VALUES ($1, $2, $3, $4::uuid, $5, $6) ON CONFLICT DO NOTHING`,
		source, rowKey, kind, guid, old, fresh); err != nil {
		return fmt.Errorf("guidswitch: record a moved digest: %w", err)
	}
	return nil
}

var digestTables = []string{bindingsTable, releasesTable}

// DigestReaders are the two readers of the stored definition of a version, the
// one before the switch and the one after it. Both are the server's own code,
// so the step does not copy the projection of the definition.
type DigestReaders struct {
	// Old reads the definition of a version as the server reads it now, under
	// the numbers. found is false when the project holds no such version. It is
	// asked before the first change.
	Old func(ctx context.Context, project, application, version int64) (definition []byte, found bool, err error)
	// New reads the definition of the same version under the GUIDs, after the
	// conversion, in the transaction of the unit. nil means that no reader of
	// the converted database exists: then no digest can be computed again, and
	// the switch is refused while one is valid.
	New func(ctx context.Context, tx pgx.Tx, project, application, version uuid.UUID) (definition []byte, found bool, err error)
}

// DigestSteps returns the two steps for the definition digests of bindings and
// releases: the audit for Options.Before and the new digests for Options.After.
// A digest is computed again only where the old one was valid when the audit
// read it, so a binding that matched stays matching and one that did not stays
// not matching.
func DigestSteps(readers DigestReaders) (before, after Step) {
	return digestAuditStep{readers: readers}, digestsStep{readers: readers}
}

// Querier is what a pool and a transaction both give (reads only are made).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// digestRow is one row with a digest and what the audit found.
type digestRow struct {
	table, key               string
	project, app, versionOld int64
	valid                    bool
}

// auditDigests reads the rows of a digest table and says which digest is valid
// under the numbers. It reads only.
func auditDigests(ctx context.Context, db Querier, readers DigestReaders) ([]digestRow, error) {
	if readers.Old == nil {
		return nil, errors.New("guidswitch: the digest audit needs the reader of the definition under the numbers")
	}
	var out []digestRow
	for _, table := range digestTables {
		exists, err := tableExists(ctx, db, table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		type stored struct {
			key                            string
			project, application, versionN int64
			digest                         []byte
		}
		rows, err := db.Query(ctx, `SELECT id::text, tenant_project_id, application_id, application_version_id, definition_digest FROM `+table+` ORDER BY id::text`)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: read %s: %w", table, err)
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
			var s stored
			err := row.Scan(&s.key, &s.project, &s.application, &s.versionN, &s.digest)
			return s, err
		})
		if err != nil {
			return nil, fmt.Errorf("guidswitch: read %s: %w", table, err)
		}
		for _, s := range list {
			valid, err := digestIsValid(ctx, readers, s.project, s.application, s.versionN, s.digest)
			if err != nil {
				return nil, fmt.Errorf("guidswitch: %s, row %s: %w", table, s.key, err)
			}
			out = append(out, digestRow{table: table, key: s.key, project: s.project, app: s.application, versionOld: s.versionN, valid: valid})
		}
	}
	return out, nil
}

// digestIsValid says that the stored digest is the digest of the version as the
// server reads it now. A version that is not found, or a definition that the
// digest refuses, makes it not valid.
func digestIsValid(ctx context.Context, readers DigestReaders, project, application, version int64, stored []byte) (bool, error) {
	definition, found, err := readers.Old(ctx, project, application, version)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	digest, err := agentidentity.LegacyVersionDefinitionDigest(project, application, version, definition)
	if err != nil {
		return false, nil
	}
	return string(digest[:]) == string(stored), nil
}

// CheckDigests reads and changes nothing. It refuses, before the first change,
// a database that holds a valid digest while no reader of the converted
// database is given. A database with no valid digest passes.
func CheckDigests(ctx context.Context, db Querier, readers DigestReaders) error {
	if readers.New != nil {
		return nil
	}
	rows, err := auditDigests(ctx, db, readers)
	if err != nil {
		return err
	}
	var problems []error
	for _, table := range digestTables {
		valid := 0
		for _, r := range rows {
			if r.table == table && r.valid {
				valid++
			}
		}
		if valid > 0 {
			problems = append(problems, fmt.Errorf("%w: %s holds %d valid digests", ErrDigestsNotSettled, table, valid))
		}
	}
	return errors.Join(problems...)
}

/* ── before: the audit ─────────────────────────────────────────────────── */

type digestAuditStep struct{ readers DigestReaders }

func (digestAuditStep) Name() string { return "digests-audit" }

// Units: one unit. It records, while the numbers exist, which digests are
// valid, and lifts the guard of the releases so that the conversion can change
// the rows. The guard is put back by the step "digests".
func (s digestAuditStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{{Key: "audit", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		rows, err := auditDigests(ctx, tx, s.readers)
		if err != nil {
			return nil, err
		}
		if err := ensureDigestMoves(ctx, tx); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+digestAuditTable+` (relation text NOT NULL, row_key text NOT NULL, valid boolean NOT NULL, PRIMARY KEY (relation, row_key))`); err != nil {
			return nil, fmt.Errorf("guidswitch: create the digest audit: %w", err)
		}
		detail := map[string]any{"valid": 0, "not valid": 0}
		for _, r := range rows {
			if _, err := tx.Exec(ctx, `INSERT INTO `+digestAuditTable+` (relation, row_key, valid) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, r.table, r.key, r.valid); err != nil {
				return nil, fmt.Errorf("guidswitch: record the digest audit: %w", err)
			}
			if r.valid {
				detail["valid"] = detail["valid"].(int) + 1
			} else {
				detail["not valid"] = detail["not valid"].(int) + 1
			}
		}
		if exists, err := tableExists(ctx, tx, releasesTable); err != nil {
			return nil, err
		} else if exists {
			if _, err := tx.Exec(ctx, `ALTER TABLE `+releasesTable+` DISABLE TRIGGER `+releaseGuardTrigger); err != nil {
				return nil, fmt.Errorf("guidswitch: lift the guard of the releases: %w", err)
			}
		}
		return detail, nil
	}}}, nil
}

/* ── after: the new digests ────────────────────────────────────────────── */

type digestsStep struct{ readers DigestReaders }

func (digestsStep) Name() string { return "digests" }

// releaseDefinitionPaths are the ids inside the frozen definition of a release,
// which the core leaves to this step because the row is guarded.
var releaseDefinitionPaths = []struct{ path, kind string }{
	{"$..application_id", KindAgent},
	{"$..author_id", KindUser},
	{"$..configuration_project_id", KindProject},
	{"$..model_project_id", KindProject},
	{"$..project_id", KindProject},
	{"$..toolkit_id", KindToolkit},
}

// Converts names the columns of the list that this step converts.
func (digestsStep) Converts() []string {
	var keys []string
	for _, p := range releaseDefinitionPaths {
		keys = append(keys, "shared "+releasesTable+".definition "+p.path)
	}
	return keys
}

func (s digestsStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{
		{Key: "bindings", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return s.settle(ctx, tx, bindingsTable)
		}},
		{Key: "releases", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			detail, err := s.settle(ctx, tx, releasesTable)
			if err != nil {
				return nil, err
			}
			converted, perPath, err := rewriteReleaseDefinitions(ctx, tx)
			if err != nil {
				return nil, err
			}
			detail["definitions rewritten"] = converted
			for k, v := range perPath {
				detail[k] = v
			}
			return detail, nil
		}},
		// The guard comes back and the audit goes only when both are done.
		{Key: "finish", Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			if exists, err := tableExists(ctx, tx, releasesTable); err != nil {
				return nil, err
			} else if exists {
				if _, err := tx.Exec(ctx, `ALTER TABLE `+releasesTable+` ENABLE TRIGGER `+releaseGuardTrigger); err != nil {
					return nil, fmt.Errorf("guidswitch: put back the guard of the releases: %w", err)
				}
			}
			_, err := tx.Exec(ctx, `DROP TABLE IF EXISTS `+digestAuditTable)
			return map[string]any{}, err
		}},
	}, nil
}

// settle computes the digest again for the rows whose old digest was valid.
func (s digestsStep) settle(ctx context.Context, tx pgx.Tx, table string) (map[string]any, error) {
	detail := map[string]any{"computed again": 0, "left (not valid before)": 0, "left (no audit row)": 0}
	if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
		return detail, err
	}
	if exists, err := tableExists(ctx, tx, digestAuditTable); err != nil || !exists {
		return nil, errors.Join(err, errors.New("guidswitch: the digest audit is missing; it is written before the first change"))
	}
	// The audit is from before the change: it names a release by its number, which
	// is in seq now (a table without the column still has the number in id).
	auditKey := `t.id::text`
	if table == releasesTable {
		auditKey = `COALESCE(to_jsonb(t) ->> 'seq', t.id::text)`
	}
	rows, err := tx.Query(ctx, `
SELECT t.id::text, t.tenant_project_id::text, t.application_id::text, t.application_version_id::text, t.definition_digest, COALESCE(a.valid, false), a.relation IS NULL
  FROM `+table+` AS t
  LEFT JOIN `+digestAuditTable+` AS a ON a.relation = $1 AND a.row_key = `+auditKey+`
 ORDER BY t.id::text FOR UPDATE OF t`, table)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read %s: %w", table, err)
	}
	type entry struct {
		key, project, application, version string
		digest                             []byte
		valid, unaudited                   bool
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var e entry
		err := row.Scan(&e.key, &e.project, &e.application, &e.version, &e.digest, &e.valid, &e.unaudited)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read %s: %w", table, err)
	}
	for _, e := range list {
		if e.unaudited {
			// Added after the audit: nothing says it was valid, so it is not
			// computed again, and the operator is told.
			detail["left (no audit row)"] = detail["left (no audit row)"].(int) + 1
			continue
		}
		if !e.valid {
			// Stays as it was: a digest of the old form that no version has.
			detail["left (not valid before)"] = detail["left (not valid before)"].(int) + 1
			continue
		}
		if s.readers.New == nil {
			return nil, fmt.Errorf("%w: %s, row %s", ErrDigestsNotSettled, table, e.key)
		}
		project, application, version, err := parseGUIDs(e.project, e.application, e.version)
		if err != nil {
			return nil, fmt.Errorf("%w: %s, row %s: %v", ErrDigestLost, table, e.key, err)
		}
		definition, found, err := s.readers.New(ctx, tx, project, application, version)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: %s, row %s: %w", table, e.key, err)
		}
		if !found {
			return nil, fmt.Errorf("%w: %s, row %s: the version is not found under its GUIDs", ErrDigestLost, table, e.key)
		}
		digest, err := agentidentity.VersionDefinitionDigestGUID(project, application, version, definition)
		if err != nil {
			return nil, fmt.Errorf("%w: %s, row %s: %v", ErrDigestLost, table, e.key, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE `+table+` SET definition_digest = $2 WHERE id::text = $1`, e.key, digest[:]); err != nil {
			return nil, fmt.Errorf("guidswitch: write %s, row %s: %w", table, e.key, err)
		}
		if err := recordDigestMove(ctx, tx, table, e.key, KindAgentVersion, version.String(), e.digest, digest[:]); err != nil {
			return nil, err
		}
		detail["computed again"] = detail["computed again"].(int) + 1
	}
	return detail, nil
}

func parseGUIDs(project, application, version string) (p, a, v uuid.UUID, err error) {
	if p, err = uuid.Parse(project); err != nil {
		return
	}
	if a, err = uuid.Parse(application); err != nil {
		return
	}
	v, err = uuid.Parse(version)
	return
}

// rewriteReleaseDefinitions puts GUIDs into the ids of the frozen definition of
// every release. A number that names no object stays as it is: the definition
// is the evidence of what was published, and no reader resolves it.
func rewriteReleaseDefinitions(ctx context.Context, tx pgx.Tx) (int, map[string]int, error) {
	perPath := map[string]int{}
	if exists, err := tableExists(ctx, tx, releasesTable); err != nil || !exists {
		return 0, nil, err
	}
	rows, err := tx.Query(ctx, `
SELECT r.id::text, m.old_id, r.definition::text
  FROM `+releasesTable+` AS r
  JOIN elitea_switch.guid_map AS m ON m.kind = 'project' AND m.guid = r.tenant_project_id::uuid
 ORDER BY r.id::text FOR UPDATE OF r`)
	if err != nil {
		return 0, nil, fmt.Errorf("guidswitch: read the definitions of the releases: %w", err)
	}
	type release struct {
		key        string
		project    int64
		definition []byte
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (release, error) {
		var r release
		var text string
		err := row.Scan(&r.key, &r.project, &text)
		r.definition = []byte(text)
		return r, err
	})
	if err != nil {
		return 0, nil, fmt.Errorf("guidswitch: read the definitions of the releases: %w", err)
	}
	changed := 0
	resolveMedia := mediaProjectGUID(ctx, tx, map[string]string{})
	for _, r := range list {
		document := r.definition
		for _, p := range releaseDefinitionPaths {
			path, err := ParsePath(p.path)
			if err != nil {
				return changed, nil, err
			}
			scopeProject := r.project
			kind := p.kind
			w := &rewriter{path: path, onDelete: OnKeepNumber, where: "release " + r.key + " " + p.path, resolve: func(number int64) (string, bool, error) {
				spec, _ := lookupKind(kind)
				owner := mapProjectOf(spec, scopeProject, number)
				var guid string
				err := tx.QueryRow(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = $1 AND project_id = $2 AND old_id = $3`, kind, owner, number).Scan(&guid)
				if errors.Is(err, pgx.ErrNoRows) {
					return "", false, nil
				}
				return guid, err == nil, err
			}}
			next, did, err := w.rewrite(document)
			if err != nil {
				return changed, nil, err
			}
			perPath[p.path+" converted"] += w.Converted
			perPath[p.path+" kept"] += w.Kept
			if did {
				document = next
			}
		}
		// A stored URL of the media or the artifacts names its project by number.
		text, done, left, err := rewriteMediaURLs(string(document), resolveMedia)
		if err != nil {
			return changed, nil, fmt.Errorf("guidswitch: the definition of release %s: %w", r.key, err)
		}
		perPath["media urls converted"] += done
		perPath["media urls kept (project gone)"] += left
		document = []byte(text)
		if !json.Valid(document) {
			return changed, nil, fmt.Errorf("guidswitch: the definition of release %s is not JSON after the rewrite", r.key)
		}
		if string(document) == string(r.definition) {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE `+releasesTable+` SET definition = $2::jsonb WHERE id::text = $1`, r.key, string(document)); err != nil {
			return changed, nil, fmt.Errorf("guidswitch: write the definition of release %s: %w", r.key, err)
		}
		changed++
	}
	return changed, nil, nil
}
