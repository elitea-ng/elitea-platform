// Package vaultrotation moves everything the vault master key protects onto
// the key ring's active key id while the platform serves traffic (issue
// 2957, ADR-0011 secret lifecycle step 7).
//
// Two kinds of rows carry a key id:
//
//   - centry.secrets_key: each project key, wrapped under the kid in its
//     key_id column (NULL is legacy, #2956). The routine re-wraps a row not on
//     the active kid; with RekeyProjects it gives the project a new project
//     key and re-encrypts its centry.secrets_data row with it, so a project
//     key that leaked before the rotation opens nothing afterwards.
//   - the stores sealed under a key derived from the master key
//     (internal/vaultseal): their envelopes name their kid. The routine
//     re-seals each live envelope not on the active kid.
//
// The two stateless values (governed MCP authorization references, one hour,
// and the MCP response cursor, 24 hours) are not stored and are not
// re-sealed: an old one opens while its kid is in the ring and expires.
//
// Every batch is one transaction over rows locked FOR UPDATE SKIP LOCKED: a
// row a request holds is skipped and taken by the next pass, and every
// writer seals under the active kid, so passes converge. A pass is
// idempotent (a row on the active kid is not selected) and resumable (an
// interrupted pass leaves every committed batch done and the rest for the
// next). Each batch that changed a row appends one security audit event in
// its own transaction. A row that does not open changes nothing, so it writes
// no event: the scheduled pass would otherwise record the same row every ten
// minutes. It is counted in the result and in the metric (Metrics).
//
// Census answers how many live rows each store still holds under each kid:
// once a kid counts zero everywhere (and the two stateless values have had
// their lifetime), the operator can remove it from the ring.
//
// Nothing here logs, returns or audits key material or plaintext.
package vaultrotation

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/governedmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/entra/delegationstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftapps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftlogin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// ProjectKeysStore is the store name of centry.secrets_key in reports.
const ProjectKeysStore = "project_keys"

// Action is the security audit action of one batch.
const (
	ActionRewrapped = "vault.key_rotation.rewrapped"
	ActionRekeyed   = "vault.key_rotation.rekeyed"
	ActionResealed  = "vault.key_rotation.resealed"
)

// StatelessLabels are the derivation labels of the values that are never
// stored, so never re-sealed nor counted. They are listed so the source test
// can prove every label is either a table or here.
var StatelessLabels = []string{governedmcp.ReferenceLabel, mcp.ResumeCursorKeyLabel,
	// The LLM gateway's per-call credential grant (issue #2973): minted
	// under the active kid, verified under every kid, valid for minutes.
	gatewaygrant.KeyInfo}

// Tables is every stored HKDF-derived table, from the store packages that
// own them, as the converted (GUID) database holds them: a store whose
// additional data names a project, a toolkit or a person is read with that id as GUID
// text (decision 7 of ADR-0068). The upgrade itself seals the old forms again
// (internal/guidswitchstores); this list serves the server after it.
func Tables() []vaultseal.Table {
	return []vaultseal.Table{
		afterSwitch(mcpoauth.ClientsTable(), mcpoauth.ClientsAADAfterSwitch, "project_id", "actor_id"),
		afterSwitch(mcpoauth.TokensTable(), mcpoauth.TokensAADAfterSwitch, "project_id", "actor_id", "toolkit_id"),
		afterSwitch(provideroauth.GrantsTable(), provideroauth.GrantsAADAfterSwitch, "tenant_project_id", "subject_user_id"),
		afterSwitch(provideroauth.ConsentStatesTable(), provideroauth.ConsentStatesAADAfterSwitch, "tenant_project_id", "user_id"),
		microsoftapps.AppsTable(),
		auditexport.SinkSecretsTable(),
		afterSwitch(microsoftlogin.StatesTable(), microsoftlogin.StatesAADAfterSwitch, "tenant_project_id", "user_id"),
		afterSwitch(microsoftlogin.HandoffsTable(), microsoftlogin.HandoffsAADAfterSwitch, "tenant_project_id", "user_id"),
		afterSwitch(delegationstore.DelegationsTable(), delegationstore.DelegationsAADAfterSwitch, "tenant_project_id"),
		afterSwitch(delegationstore.SignInsTable(), delegationstore.SignInsAADAfterSwitch, "user_id"),
		afterSwitch(slots.Table(), slots.TableAADAfterSwitch, "person_id"),
		objectkeys.Table(),
	}
}

// afterSwitch gives table the additional data of the converted database: the
// columns named in moved hold GUIDs there, so they are selected as text, which
// is the form the additional data writes.
func afterSwitch(table vaultseal.Table, aad func(column string, fields []any) ([]byte, error), moved ...string) vaultseal.Table {
	fields := slices.Clone(table.Fields)
	for i, field := range fields {
		if slices.Contains(moved, field) {
			fields[i] = field + "::text"
		}
	}
	table.Fields = fields
	table.AAD = aad
	return table
}

// DB is what the routine needs from a pool.
type DB interface {
	vaultseal.DB
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Options bound one Run.
type Options struct {
	// BatchSize is the rows per transaction; 0 means 100.
	BatchSize int
	// MaxRows stops each store after this many rows examined; 0 means no
	// bound. A test uses it to interrupt a pass.
	MaxRows int
	// RekeyProjects gives every project whose key row is not on the active
	// kid a new project key instead of re-wrapping the old one (see the
	// package comment and projectSelect).
	RekeyProjects bool
	// Principal is the audit principal: "operator" for the command, the
	// routine id for the scheduled pass.
	Principal string
}

// Rotator runs the rotation over one ring.
type Rotator struct {
	db      DB
	ring    *vaultkey.Ring
	audit   securityaudit.Appender
	metrics *Metrics
}

// New builds a rotator. Every argument but metrics is required.
func New(db DB, ring *vaultkey.Ring, audit securityaudit.Appender, metrics *Metrics) (*Rotator, error) {
	if db == nil || ring == nil || audit == nil {
		return nil, errors.New("vaultrotation: a database, the vault key ring and a security audit appender are required")
	}
	return &Rotator{db: db, ring: ring, audit: audit, metrics: metrics}, nil
}

// StoreResult is one store's outcome of a Run.
type StoreResult struct {
	Store    string `json:"store"`
	Examined int    `json:"examined"`
	Changed  int    `json:"changed"`
	Failed   int    `json:"failed"`
}

// Result is a Run's outcome, one entry per store.
type Result struct {
	ActiveKeyID string        `json:"active_key_id"`
	Stores      []StoreResult `json:"stores"`
}

// Changed is the rows changed over every store.
func (r Result) Changed() int {
	n := 0
	for _, s := range r.Stores {
		n += s.Changed
	}
	return n
}

// Failed is the rows that did not open over every store.
func (r Result) Failed() int {
	n := 0
	for _, s := range r.Stores {
		n += s.Failed
	}
	return n
}

// Run does one pass over the project keys and every table. A row that does
// not open is counted in Failed and left as it is; Run goes on with the
// others. A database error stops Run.
func (r *Rotator) Run(ctx context.Context, opts Options) (Result, error) {
	if opts.Principal == "" {
		opts.Principal = "operator"
	}
	result := Result{ActiveKeyID: r.ring.Active()}
	projects, err := r.rotateProjectKeys(ctx, opts)
	result.Stores = append(result.Stores, projects)
	r.metrics.record(projects)
	if err != nil {
		return result, err
	}
	for _, table := range Tables() {
		sealer, err := vaultseal.New(r.ring, table.Label)
		if err != nil {
			return result, err
		}
		totals, err := vaultseal.ResealTable(ctx, r.db, sealer, table, vaultseal.ResealOptions{
			BatchSize: opts.BatchSize, MaxRows: opts.MaxRows,
			OnBatch: func(ctx context.Context, tx pgx.Tx, batch vaultseal.Batch) error {
				return r.audit.Append(ctx, tx, r.event(ActionResealed, batch.Table, batch.Resealed, batch.Failed, opts.Principal))
			},
		})
		store := StoreResult{Store: table.Name, Examined: totals.Examined, Changed: totals.Resealed, Failed: totals.Failed}
		result.Stores = append(result.Stores, store)
		r.metrics.record(store)
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

func (r *Rotator) event(action, store string, changed, failed int, principal string) securityaudit.SecurityEvent {
	return securityaudit.SecurityEvent{
		Type: securityaudit.TypeConfigChanged, Action: action, PrincipalRef: principal,
		ResourceType: "vault_key_ring", ResourceID: r.ring.Active(),
		Reasons: []string{"store:" + store, "to_key_id:" + r.ring.Active(),
			"changed:" + strconv.Itoa(changed), "failed:" + strconv.Itoa(failed)},
	}
}

// projectSelect picks the key rows not on the active kid. Both modes select
// the same rows: a re-key replaces the re-wrap of a row, it does not add a
// pass over rows already on the active kid, so a second pass changes nothing.
// To re-key again, rotate to a new kid.
const projectSelect = `
SELECT k.id, k.data, k.key_id
  FROM centry.secrets_key AS k
 WHERE ($1 OR k.id > $2) AND COALESCE(NULLIF(k.key_id, ''), 'legacy') <> $3
 ORDER BY k.id
 LIMIT $4
 FOR UPDATE SKIP LOCKED`

// dataSelect locks the data rows of the selected key rows. Every vault
// writer locks a vault's key row and data row together, so the batch holds
// both before it reads the data: no writer changes a vault under it, and a
// vault whose data row another transaction holds is left for the next pass.
const dataSelect = `
SELECT id, data FROM centry.secrets_data WHERE id = ANY($1) ORDER BY id FOR UPDATE SKIP LOCKED`

const dataExists = `SELECT id FROM centry.secrets_data WHERE id = ANY($1)`

func (r *Rotator) rotateProjectKeys(ctx context.Context, opts Options) (StoreResult, error) {
	res := StoreResult{Store: ProjectKeysStore}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	action := ActionRewrapped
	if opts.RekeyProjects {
		action = ActionRekeyed
	}
	query := projectSelect
	last, first := "", true
	for {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		limit := batchSize
		if opts.MaxRows > 0 {
			if res.Examined >= opts.MaxRows {
				return res, nil
			}
			limit = min(limit, opts.MaxRows-res.Examined)
		}
		examined, next, changed, failed, err := r.projectBatch(ctx, query, first, last, limit, opts, action)
		res.Examined += examined
		res.Changed += changed
		res.Failed += failed
		if err != nil {
			return res, err
		}
		if examined < limit {
			return res, nil
		}
		first, last = false, next
	}
}

func (r *Rotator) projectBatch(ctx context.Context, query string, first bool, last string, limit int,
	opts Options, action string,
) (examined int, next string, changed, failed int, err error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, "", 0, 0, fmt.Errorf("vaultrotation: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	keys, err := selectProjectKeys(ctx, tx, query, first, last, r.ring.Active(), limit)
	if missingRelation(err) {
		return 0, "", 0, 0, nil
	}
	if err != nil {
		return 0, "", 0, 0, err
	}
	examined = len(keys)
	if examined == 0 {
		return 0, "", 0, 0, nil
	}
	next = keys[len(keys)-1].id
	data, held, err := lockProjectData(ctx, tx, keys)
	if err != nil {
		return 0, "", 0, 0, err
	}
	active := r.ring.Active()
	for _, row := range keys {
		blob, exists := data[row.id]
		if exists && !held[row.id] {
			continue // another transaction holds the data row: next pass
		}
		var newKey, newData []byte
		if opts.RekeyProjects {
			newKey, newData, err = centrysecrets.RekeyWithRing(r.ring, row.keyID, row.key, blob)
		} else {
			newKey, err = centrysecrets.RewrapWithRing(r.ring, row.keyID, row.key, blob)
		}
		if err != nil {
			failed++
			continue
		}
		if newData != nil {
			if _, err := tx.Exec(ctx, `UPDATE centry.secrets_data SET data = $2 WHERE id = $1`, row.id, newData); err != nil {
				return 0, "", 0, 0, fmt.Errorf("vaultrotation: write a re-keyed vault: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE centry.secrets_key SET data = $2, key_id = $3 WHERE id = $1`,
			row.id, newKey, active); err != nil {
			return 0, "", 0, 0, fmt.Errorf("vaultrotation: write a project key: %w", err)
		}
		clear(newKey)
		clear(newData)
		changed++
	}
	if changed > 0 {
		if err := r.audit.Append(ctx, tx, r.event(action, ProjectKeysStore, changed, failed, opts.Principal)); err != nil {
			return 0, "", 0, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", 0, 0, fmt.Errorf("vaultrotation: commit: %w", err)
	}
	return examined, next, changed, failed, nil
}

type projectKey struct {
	id    string
	key   []byte
	keyID *string
}

func selectProjectKeys(ctx context.Context, tx pgx.Tx, query string, first bool, last, active string, limit int) ([]projectKey, error) {
	rows, err := tx.Query(ctx, query, first, last, active, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []projectKey
	for rows.Next() {
		var row projectKey
		if err := rows.Scan(&row.id, &row.key, &row.keyID); err != nil {
			return nil, fmt.Errorf("vaultrotation: scan project keys: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// lockProjectData answers the data row of each key row (nil when it has
// none) and which of them this transaction now holds.
func lockProjectData(ctx context.Context, tx pgx.Tx, keys []projectKey) (map[string][]byte, map[string]bool, error) {
	ids := make([]string, len(keys))
	for i, k := range keys {
		ids[i] = k.id
	}
	data := map[string][]byte{}
	held := map[string]bool{}
	rows, err := tx.Query(ctx, dataSelect, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("vaultrotation: lock vault data: %w", err)
	}
	for rows.Next() {
		var id string
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("vaultrotation: lock vault data: %w", err)
		}
		data[id], held[id] = blob, true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("vaultrotation: lock vault data: %w", err)
	}
	rows, err = tx.Query(ctx, dataExists, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("vaultrotation: read vault data: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, nil, fmt.Errorf("vaultrotation: read vault data: %w", err)
		}
		if _, ok := data[id]; !ok {
			data[id] = nil
		}
	}
	return data, held, rows.Err()
}

func missingRelation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}
