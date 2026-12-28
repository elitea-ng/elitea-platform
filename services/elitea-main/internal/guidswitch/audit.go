package guidswitch

// Audit evidence at the switch (ADR-0068, decision 10, story 20).
//
// Old evidence is not changed: no row of an audit table is rewritten, and the
// hashes of the old chains are over the numbers as they were written. This file
// does the four things the switch itself must do for the evidence.
//
//   - Before the first change, CheckAuditOutbox refuses a start while an event
//     of the security audit waits in its outbox. Such a row is already chained
//     with its number, and what the relay and the exporter would do with it after
//     the switch is not defined. The operator lets the relay finish while the
//     servers still run, then stops them (the same rule as for the command
//     outbox, QueuesDrained).
//   - AuditEvidenceSteps (Options.After) settles the nine columns that keep their
//     old number (the list says keep-number): the core never touches them, and
//     this step claims them, so the helper tables may go. Of them, legal_holds
//     gets the GUID of its project and its agent in two new columns beside the
//     number, so a hold is found by either form. A hold on an object that no
//     longer exists keeps its number only. The number stays as the evidence of
//     the hold and keeps protecting the old rows, which carry numbers too. The
//     other eight are copies inside evidence (the frozen definition of a release,
//     the copy of a rule) and are not changed: the mapping file joins them.
//   - AuditClosingSteps (Options.Last) runs after the mapping file is written. It
//     appends one closing event to each old chain, and the event names the new
//     chain and holds the SHA-256 of the mapping file. A chain that ends this way
//     verifies from its first event to the closing one, and the new chain starts
//     where the closing event points.
//   - The counters of the security rules restart (runtime.go, signalCountersStep).
//
// # The names of the new chains
//
// A chain is a partition. The new partition of a project is the GUID of the
// project in its lower-case hyphenated form. The new platform partition is the
// nil GUID (NilGUID): the number 0 became it. The old partitions "0" and "<n>"
// keep their rows and never get another event after the closing one. The tables
// that hold the new chain are shared migration 0432 and the writers are
// securityaudit.Appender and the trigger of centry.audit_events. The closing unit
// refuses to run on a database that lacks that storage (ErrNewChainStorageMissing),
// so no old chain ends at nothing. Each closing unit appends the closing event to
// the old chain, marks the old partition closed_to the new one (an old partition
// takes no more events), and starts the new chain with an opening event that names
// the old chain and the hash of its last event.
//
// # What a hold covers
//
// A hold keeps the number next to the GUID. The readers of the retention jobs
// (repos/legal_hold_match.go) compare both sides as text, so a hold on a number
// protects old evidence, a hold on a GUID protects new evidence, and one form never
// matches the other. The mapping file is the join for the eight frozen copies:
// keep it as long as the evidence.
//
// # What is not closed here
//
// The step records of a run (one chain per run) end with the run, and the switch
// ends every open run through the normal path, which anchors the chain in the
// security audit. The ledger of security signals is closed by a closure record
// for each old partition and a closed_to mark on its head (closeSignalLedger);
// its new chains start over the hash of that record, so the command needs no
// signing key.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// NilGUID is the new platform partition of every chain, and what the number 0
// became.
const NilGUID = "00000000-0000-0000-0000-000000000000"

// Names of what the closing events say. They are read by auditors and by the
// export, so they do not change.
const (
	// ClosingAction is the action of the closing event of an old chain.
	ClosingAction = "audit.chain.closed"
	// ClosingReasonCode is the reason code of the closing event of the admin chain.
	ClosingReasonCode = "guid_switch"
	// ClosingResourceType is the resource type of the closing event of the
	// security audit; the resource id is the new partition.
	ClosingResourceType = "audit_chain"
	closingSource       = "elitea-migrate/guid-switch"
	closingPrincipal    = "elitea-migrate"
	noNewChain          = "none"
	noMappingFile       = "none"
)

// ErrAuditOutboxPending refuses a start while events of the security audit
// have not been delivered.
var ErrAuditOutboxPending = errors.New("guidswitch: events of the security audit wait in the outbox")

const auditOutboxTable = "elitea_runtime.security_audit_outbox"

// CheckAuditOutbox reads the outbox of the security audit and refuses when a row
// is not yet in the durable store, or not yet taken by the exporter. It changes
// nothing.
func CheckAuditOutbox(ctx context.Context, db rowQuerier) error {
	if err := checkOutboxRows(ctx, db); err != nil {
		return err
	}
	return checkAuditExportCursors(ctx, db)
}

// checkOutboxRows is the first half of CheckAuditOutbox: the outbox of the
// security audit. The closing of the chains asks it again after it holds the
// locks of the heads (rows that came after the start). It does not read the
// export positions of the admin audit, which the closing rows of the other unit
// move.
func checkOutboxRows(ctx context.Context, db rowQuerier) error {
	exists, err := tableExists(ctx, db, auditOutboxTable)
	if err != nil || !exists {
		return err
	}
	var unstored, unexported int64
	if err := db.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE stored_at IS NULL),
       count(*) FILTER (WHERE stored_at IS NOT NULL AND exported_at IS NULL)
  FROM `+auditOutboxTable).Scan(&unstored, &unexported); err != nil {
		return fmt.Errorf("guidswitch: read the security audit outbox: %w", err)
	}
	if unstored+unexported > 0 {
		return fmt.Errorf("%w: %d not stored yet and %d not exported yet; let the relay finish while the servers run, then stop them and start the switch. If the exporter is down, repair it; if it is not wanted any more, remove its setting and let the relay finish without it", ErrAuditOutboxPending, unstored, unexported)
	}
	return nil
}

// ErrAuditExportBehind refuses a start while a sink of the admin audit export
// has not taken every event yet.
var ErrAuditExportBehind = errors.New("guidswitch: the export of the admin audit is behind")

// checkAuditExportCursors counts the events of the admin audit that lie beyond
// the position of a sink. A sink that is no longer configured has no position
// (the relay removes it), so it never blocks.
func checkAuditExportCursors(ctx context.Context, db rowQuerier) error {
	for _, table := range []string{"elitea_runtime.audit_export_cursors", "elitea_runtime.audit_export_sinks", "centry.audit_events"} {
		exists, err := tableExists(ctx, db, table)
		if err != nil || !exists {
			return err
		}
	}
	var behind int64
	var sink string
	err := db.QueryRow(ctx, `
SELECT coalesce(max(n), 0), coalesce((array_agg(sink ORDER BY n DESC))[1], '') FROM (
  SELECT k.name AS sink, (SELECT count(*) FROM centry.audit_events e
                   WHERE e.export_txid <> 0 AND (e.export_txid, e.id) > (c.last_txid, c.last_id)) AS n
    FROM elitea_runtime.audit_export_cursors c
    JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id AND k.enabled
   WHERE c.stream = 'admin_audit') q`).Scan(&behind, &sink)
	if err != nil {
		return fmt.Errorf("guidswitch: read the export positions of the admin audit: %w", err)
	}
	if behind > 0 {
		return fmt.Errorf("%w: sink %q has %d events to take; let the relay finish while the servers run, then stop them and start the switch. If the sink is not wanted any more, remove its setting", ErrAuditExportBehind, sink, behind)
	}
	return nil
}

// ErrNewChainStorageMissing refuses the closing of the old chains on a database
// that has not the storage of the new ones (shared migration 0432). A closing
// event must not point at a chain that nothing writes; the switch runs the
// migrations first, so this is a database that was not migrated.
var ErrNewChainStorageMissing = errors.New("guidswitch: the storage of the new audit chains is missing (shared migration 0432)")

// newChainStored says whether the storage of the new chains exists: the columns
// project_guid and entity_guid of centry.audit_events and the column closed_to of the heads of
// both old chains.
func newChainStored(ctx context.Context, db rowQuerier) (bool, error) {
	var found bool
	err := db.QueryRow(ctx, `
SELECT (SELECT count(*) FROM information_schema.columns
         WHERE (table_schema, table_name, column_name) IN
               (('centry', 'audit_events', 'project_guid'),
                ('centry', 'audit_events', 'entity_guid'),
                ('elitea_runtime', 'audit_events_chain_heads', 'closed_to'),
                ('elitea_runtime', 'security_audit_heads', 'closed_to'))) = 4`).Scan(&found)
	return found, err
}

// keptNumberColumns are the columns of the list that keep their number
// (on_deleted keep-number). A test compares this with the list.
var keptNumberColumns = []string{
	"shared centry.audit_events.user_id",
	"shared elitea_lifecycle.application_releases.definition $..application_id",
	"shared elitea_lifecycle.application_releases.definition $..author_id",
	"shared elitea_lifecycle.application_releases.definition $..configuration_project_id",
	"shared elitea_lifecycle.application_releases.definition $..model_project_id",
	"shared elitea_lifecycle.application_releases.definition $..project_id",
	"shared elitea_lifecycle.application_releases.definition $..toolkit_id",
	"shared elitea_runtime.db_action_rule_audit.rule_json $.project_id",
	"shared elitea_runtime.http_action_rule_audit.rule_json $.project_id",
	"shared elitea_runtime.approval_ledger.actor_user_id",
	"shared elitea_runtime.audit_deleted_accounts.user_id",
	"shared elitea_runtime.audit_events_erasure_pending.user_id",
	"shared elitea_runtime.legal_holds.agent_id",
	"shared elitea_runtime.legal_holds.project_id",
	"shared elitea_runtime.legal_holds.user_id",
	"shared elitea_runtime.run_steps.actor",
	"shared elitea_runtime.run_steps.actor_user_id",
	"shared elitea_runtime.run_steps.release_id",
}

// AuditEvidenceSteps returns the steps for Options.After.
func AuditEvidenceSteps() []Step { return []Step{auditEvidenceStep{}} }

// AuditClosingSteps returns the steps for Options.Last.
func AuditClosingSteps() []Step { return []Step{auditClosingStep{}} }

/* ── the columns that keep their number ────────────────────────────────── */

type auditEvidenceStep struct{}

func (auditEvidenceStep) Name() string { return "audit-evidence" }

func (auditEvidenceStep) Converts() []string { return keptNumberColumns }

const legalHoldsTable = "elitea_runtime.legal_holds"

func (auditEvidenceStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "legal-holds", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		exists, err := tableExists(ctx, tx, legalHoldsTable)
		if err != nil || !exists {
			return map[string]any{"holds": 0}, err
		}
		// The columns may already exist (a migration of the release adds them
		// too); the same statement is safe either way. The number columns are
		// not touched: they protect the old rows, which carry numbers.
		for _, statement := range []string{
			`ALTER TABLE ` + legalHoldsTable + ` ADD COLUMN IF NOT EXISTS project_guid uuid, ADD COLUMN IF NOT EXISTS agent_guid uuid, ADD COLUMN IF NOT EXISTS user_guid uuid`,
			`COMMENT ON COLUMN ` + legalHoldsTable + `.project_guid IS 'ADR-0068: the GUID of the project of the hold. project_id keeps the old number, as evidence, and is what holds old audit rows.'`,
			`COMMENT ON COLUMN ` + legalHoldsTable + `.agent_guid IS 'ADR-0068: the GUID of the agent of the hold. agent_id keeps the old number, as evidence.'`,
			`COMMENT ON COLUMN ` + legalHoldsTable + `.user_guid IS 'ADR-0068: the GUID of the person of a user hold. user_id keeps the old number, as evidence, and holds the old audit rows, which carry numbers.'`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return nil, fmt.Errorf("legal holds: %w", err)
			}
		}
		projects, err := tx.Exec(ctx, `
UPDATE `+legalHoldsTable+` h SET project_guid = m.guid
  FROM elitea_switch.guid_map m
 WHERE h.project_guid IS NULL AND m.kind = $1 AND m.project_id = h.project_id AND m.old_id = h.project_id`, KindProject)
		if err != nil {
			return nil, fmt.Errorf("legal holds, projects: %w", err)
		}
		agents, err := tx.Exec(ctx, `
UPDATE `+legalHoldsTable+` h SET agent_guid = m.guid
  FROM elitea_switch.guid_map m
 WHERE h.agent_guid IS NULL AND m.kind = $1 AND m.project_id = h.project_id AND m.old_id = h.agent_id`, KindAgent)
		if err != nil {
			return nil, fmt.Errorf("legal holds, agents: %w", err)
		}
		users, err := tx.Exec(ctx, `
UPDATE `+legalHoldsTable+` h SET user_guid = m.guid
  FROM elitea_switch.guid_map m
 WHERE h.user_guid IS NULL AND m.kind = $1 AND m.project_id = 0 AND m.old_id = h.user_id`, KindUser)
		if err != nil {
			return nil, fmt.Errorf("legal holds, users: %w", err)
		}
		var total, withoutProject int64
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE project_id IS NOT NULL AND project_guid IS NULL) FROM `+legalHoldsTable).Scan(&total, &withoutProject); err != nil {
			return nil, err
		}
		return map[string]any{"holds": total, "project_guids": projects.RowsAffected(), "agent_guids": agents.RowsAffected(), "user_guids": users.RowsAffected(), "holds_of_deleted_projects": withoutProject}, nil
	}}}, nil
}

/* ── the closing events ────────────────────────────────────────────────── */

const (
	// OpeningAction is the action of the first event of a new chain. Its reason
	// names the last event of the old chain by its hash.
	OpeningAction = "audit.chain.opened"
	closedByKey   = "closed_by:"
)

type auditClosingStep struct{}

func (auditClosingStep) Name() string { return "audit-closing" }

func (auditClosingStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{
		{Key: "admin-chain", Group: groupShared, Run: closeAdminChain},
		{Key: "security-chain", Group: groupShared, Run: closeSecurityChains},
		{Key: "signal-ledger", Group: groupShared, Run: closeSignalLedger},
		{Key: "run-chains", Group: groupShared, Run: reportRunChains},
	}, nil
}

// MappingSHA256 is the SHA-256 of the mapping (the table of the upgrade, else
// the file of the switch command), as the export step recorded it. It is "" when
// the run kept none.
func MappingSHA256(ctx context.Context, db rowQuerier) (string, error) {
	var sum *string
	err := db.QueryRow(ctx, `SELECT detail->>'sha256' FROM elitea_switch.progress WHERE step = 'export' AND unit IN ('table', 'file') ORDER BY unit DESC LIMIT 1`).Scan(&sum)
	if errors.Is(err, pgx.ErrNoRows) || sum == nil {
		return "", nil
	}
	return *sum, err
}

func sumOrNone(sum string) string {
	if sum == "" {
		return noMappingFile
	}
	return sum
}

// closeAdminChain closes the old chain of centry.audit_events and opens the new
// one, in one transaction:
//
//  1. the head of '0' is locked, so no insert slips in between, and the export
//     positions are read again (a sink that fell behind after the start refuses
//     the closing, as the start does);
//  2. the closing row goes into the old chain, which verifies up to and with it;
//  3. the old head is marked closed to the nil GUID, and the head of the new
//     chain is created;
//  4. the head of the new chain starts at the hash of the closing row, so the
//     first link of the new chain is hashed over it and the two chains are one
//     for the verifier (audit.VerifyChainSeries). The text of the first row
//     (closed_by) is for people; it is not what the verifier trusts.
func closeAdminChain(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	exists, err := tableExists(ctx, tx, "centry.audit_events")
	if err != nil || !exists {
		return map[string]any{"closed": false}, err
	}
	sum, err := MappingSHA256(ctx, tx)
	if err != nil {
		return nil, err
	}
	stored, err := newChainStored(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !stored {
		return nil, ErrNewChainStorageMissing
	}
	next := NilGUID
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.audit_events_chain_heads AS h (partition_key) VALUES ('0')
ON CONFLICT (partition_key) DO UPDATE SET partition_key = h.partition_key`); err != nil {
		return nil, fmt.Errorf("lock the head of the admin audit chain: %w", err)
	}
	if err := checkAuditExportCursors(ctx, tx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO centry.audit_events (event_type, action, entity_type, entity_name, reason_code, reason, is_error)
VALUES ('admin_task', $1, $2, $3, $4, $5, false)`,
		ClosingAction, ClosingResourceType, next, ClosingReasonCode,
		"new_chain:"+next+" mapping_sha256:"+sumOrNone(sum)); err != nil {
		return nil, fmt.Errorf("close the admin audit chain: %w", err)
	}
	var closingHash []byte
	if err := tx.QueryRow(ctx, `
UPDATE elitea_runtime.audit_events_chain_heads SET closed_to = $1, updated_at = clock_timestamp()
 WHERE partition_key = '0' AND closed_to IS NULL RETURNING last_hash`, NilGUID).Scan(&closingHash); err != nil {
		return nil, fmt.Errorf("mark the admin audit chain closed: %w", err)
	}
	// The head of the new chain exists before its first row, so the trigger
	// finds it; the row itself is chained by the trigger of the table.
	// The head starts at the hash of the closing row (last_hash and the prune
	// anchor), so the first link of the new chain is sha256(closing hash ||
	// row): the join of the two chains is inside the hash chain, not in a text
	// column.
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key, last_hash, pruned_hash) VALUES ($1, $2, $2)
ON CONFLICT (partition_key) DO NOTHING`, NilGUID, closingHash); err != nil {
		return nil, fmt.Errorf("create the head of the new admin audit chain: %w", err)
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO centry.audit_events (event_type, action, entity_type, entity_name, reason_code, reason, is_error)
VALUES ('admin_task', $1, $2, $3, $4, $5, false)`,
		OpeningAction, ClosingResourceType, NilGUID, ClosingReasonCode,
		"old_chain:0 "+closedByKey+hex.EncodeToString(closingHash)+" mapping_sha256:"+sumOrNone(sum)); err != nil {
		return nil, fmt.Errorf("open the new admin audit chain: %w", err)
	}
	return map[string]any{"closed": true, "new_chain": next, "mapping_sha256": sumOrNone(sum), "closed_by": hex.EncodeToString(closingHash)}, nil
}

// closeSecurityChains closes every partition of the security audit that holds an
// event and opens the chain of its GUID. For each partition, in one transaction
// that holds the locks of all heads:
//
//  1. the outbox is read again: a row that appeared after the start (a server
//     that was not stopped) refuses the closing with ErrAuditOutboxPending,
//     with no override, because the rows are chained under a number and their
//     export after the switch is not defined;
//  2. the closing event goes into the old partition;
//  3. the partition is marked closed, so a late writer that names the number is
//     moved by the appender to the chain the partition is closed to (refused for
//     a project that is gone);
//  4. the first event of the new partition names the hash of the closing event.
//
// A project that no longer exists has no new chain: its event says "none" and
// its partition is closed to the nil GUID, so nothing can write to it.
func closeSecurityChains(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	exists, err := tableExists(ctx, tx, "elitea_runtime.security_audit_heads")
	if err != nil || !exists {
		return map[string]any{"closed": 0}, err
	}
	sum, err := MappingSHA256(ctx, tx)
	if err != nil {
		return nil, err
	}
	stored, err := newChainStored(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !stored {
		return nil, ErrNewChainStorageMissing
	}
	type partition struct {
		key    string
		number int64
		next   string
	}
	var partitions []partition
	rows, err := tx.Query(ctx, `
SELECT h.partition_key, m.guid::text
  FROM elitea_runtime.security_audit_heads h
  LEFT JOIN elitea_switch.guid_map m ON m.kind = $1 AND h.partition_key ~ '^[0-9]{1,18}$' AND m.project_id = h.partition_key::bigint AND m.old_id = h.partition_key::bigint
 WHERE h.last_seq > 0 AND h.closed_to IS NULL
 ORDER BY h.partition_key
   FOR UPDATE OF h`, KindProject)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of the security audit: %w", err)
	}
	for rows.Next() {
		var p partition
		var guid *string
		if err := rows.Scan(&p.key, &guid); err != nil {
			rows.Close()
			return nil, err
		}
		// The check allows 19 digits, which can be more than an int64. Such a
		// key cannot be a project, so it gets no new chain and no stop.
		number, parseErr := strconv.ParseInt(p.key, 10, 64)
		p.number = number
		switch {
		case parseErr != nil:
			p.number, p.next = -1, noNewChain
		case p.number == 0:
			p.next = NilGUID
		case guid != nil:
			p.next = *guid
		default:
			p.next = noNewChain
		}
		partitions = append(partitions, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(partitions) > 0 {
		// The heads are locked now: whatever an appender committed before this
		// point is visible, and nothing is appended after it.
		if err := checkOutboxRows(ctx, tx); err != nil {
			return nil, err
		}
	}
	appender, err := securityaudit.NewPostgresAppender(closingSource)
	if err != nil {
		return nil, err
	}
	opened := 0
	for _, p := range partitions {
		if p.number < 0 {
			continue // not a project; nothing can be appended with this key
		}
		closing, err := appender.AppendRecord(ctx, tx, securityaudit.SecurityEvent{
			Type:            securityaudit.TypeConfigChanged,
			TenantProjectID: p.number,
			Action:          ClosingAction,
			Effect:          securityaudit.EffectAllow,
			PrincipalRef:    closingPrincipal,
			ResourceType:    ClosingResourceType,
			ResourceID:      p.next,
			Reasons:         []string{ClosingReasonCode, "old_chain:" + strconv.FormatInt(p.number, 10), "new_chain:" + p.next, "mapping_sha256:" + sumOrNone(sum)},
		})
		if err != nil {
			return nil, fmt.Errorf("close the security audit chain of partition %d: %w", p.number, err)
		}
		closedTo := p.next
		if p.next == noNewChain {
			closedTo = NilGUID
		}
		if _, err := securityaudit.CloseChain(ctx, tx, p.key, closedTo); err != nil {
			return nil, fmt.Errorf("mark the security audit chain of partition %d closed: %w", p.number, err)
		}
		if p.next == noNewChain {
			continue
		}
		project, err := uuid.Parse(p.next)
		if err != nil {
			return nil, fmt.Errorf("the GUID of partition %d: %w", p.number, err)
		}
		if _, err := appender.AppendRecord(ctx, tx, securityaudit.SecurityEvent{
			Type:         securityaudit.TypeConfigChanged,
			Action:       OpeningAction,
			Effect:       securityaudit.EffectAllow,
			PrincipalRef: closingPrincipal,
			ResourceType: ClosingResourceType,
			ResourceID:   p.next,
			Reasons: []string{ClosingReasonCode, "old_chain:" + strconv.FormatInt(p.number, 10),
				closedByKey + hex.EncodeToString(closing.Hash[:]), "mapping_sha256:" + sumOrNone(sum)},
		}.InProject(project)); err != nil {
			return nil, fmt.Errorf("open the security audit chain of %s: %w", p.next, err)
		}
		opened++
	}
	return map[string]any{"closed": len(partitions), "opened": opened, "mapping_sha256": sumOrNone(sum)}, nil
}

// ErrNewLedgerStorageMissing refuses the closing of the ledger of security
// signals, or the report of the step chains, on a database that has not the
// storage of the new chains (shared migration 0433). The old chains end at a
// partition that nothing writes, so a database that was not migrated is refused.
var ErrNewLedgerStorageMissing = errors.New("guidswitch: the storage of the new signal and step chains is missing (shared migration 0433)")

// newSignalChainStored says whether the storage of the new chains of the signal
// ledger exists: the GUID columns of the rows and the column closed_to of the
// heads.
func newSignalChainStored(ctx context.Context, db rowQuerier) (bool, error) {
	var found bool
	err := db.QueryRow(ctx, `
SELECT (SELECT count(*) FROM information_schema.columns
         WHERE (table_schema, table_name, column_name) IN
               (('elitea_runtime', 'security_signals', 'project_guid'),
                ('elitea_runtime', 'security_signals', 'agent_guid'),
                ('elitea_runtime', 'security_signals', 'actor_agent_guid'),
                ('elitea_runtime', 'security_signal_heads', 'closed_to'))) = 4`).Scan(&found)
	if err != nil || !found {
		return found, err
	}
	err = db.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.security_signal_agent_guids') IS NOT NULL`).Scan(&found)
	return found, err
}

// newStepChainStored says whether the step records have the columns of the new
// form: the GUIDs of the project and the agent.
func newStepChainStored(ctx context.Context, db rowQuerier) (bool, error) {
	var found bool
	err := db.QueryRow(ctx, `
SELECT (SELECT count(*) FROM information_schema.columns
         WHERE (table_schema, table_name, column_name) IN
               (('elitea_runtime', 'run_steps', 'project_guid'),
                ('elitea_runtime', 'run_steps', 'application_guid'))) = 2`).Scan(&found)
	return found, err
}

// closeSignalLedger closes the chains of the ledger of security signals at the
// switch (ADR-0068, decision 11). The ledger has one chain for each project,
// named by its number, and it is evidence: the switch does not rewrite a row of
// it and does not append to it, because the epochs of the ledger are linked
// with a signature of the checkpoint key (ADR-0058) and the command holds no
// key. It writes, for every old partition, one closure record (what the chain
// was called, the GUID the number became, and its epoch, last row and hash at
// the switch) and marks the partition closed to the chain that follows: the
// GUID of the project, the nil GUID for the platform ("0") and for a project that
// the mapping does not know (it was deleted). A closed partition takes no more
// rows (the trigger of the heads). The new chain of a project is named by its
// GUID; its first row is chained over the hash of the closure record
// (internal/securitysignal/ledger.go), and the verifier checks the join. The
// unit refuses to run on a database that lacks the storage of the new chains
// (ErrNewLedgerStorageMissing).
func closeSignalLedger(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	for _, table := range []string{"elitea_runtime.security_signal_heads", "elitea_runtime.security_signal_chain_closures"} {
		exists, err := tableExists(ctx, tx, table)
		if err != nil || !exists {
			return map[string]any{"closed": 0}, err
		}
	}
	stored, err := newSignalChainStored(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !stored {
		return nil, ErrNewLedgerStorageMissing
	}
	sum, err := MappingSHA256(ctx, tx)
	if err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_chain_closures (partition, project_guid, mapping_sha256, last_epoch, last_seq, last_hash)
SELECT h.partition, m.guid, $2, h.epoch, h.last_seq, h.last_hash
  FROM elitea_runtime.security_signal_heads h
  LEFT JOIN elitea_switch.guid_map m ON m.kind = $1 AND h.partition ~ '^[0-9]{1,18}$' AND m.project_id = h.partition::bigint AND m.old_id = h.partition::bigint
 WHERE h.partition ~ '^(0|[1-9][0-9]{0,18})$'
ON CONFLICT (partition) DO NOTHING`, KindProject, sumOrNone(sum))
	if err != nil {
		return nil, fmt.Errorf("record the closing of the signal ledger: %w", err)
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_agent_guids (project_guid, agent_id, agent_guid)
SELECT DISTINCT c.project_guid, m.old_id, m.guid
  FROM elitea_runtime.security_signal_chain_closures c
  JOIN elitea_switch.guid_map m ON m.kind = $1 AND m.project_id = c.partition::bigint
 WHERE c.project_guid IS NOT NULL AND c.partition ~ '^[1-9][0-9]{0,18}$'
ON CONFLICT DO NOTHING`, KindAgent); err != nil {
		return nil, fmt.Errorf("record the agents of the old signal rows: %w", err)
	}
	closed, err := tx.Exec(ctx, `
UPDATE elitea_runtime.security_signal_heads h
   SET closed_to = coalesce(c.project_guid::text, '00000000-0000-0000-0000-000000000000')
  FROM elitea_runtime.security_signal_chain_closures c
 WHERE c.partition = h.partition AND h.closed_to IS NULL
   AND h.partition ~ '^(0|[1-9][0-9]{0,18})$'`)
	if err != nil {
		return nil, fmt.Errorf("close the partitions of the signal ledger: %w", err)
	}
	return map[string]any{"closed": tag.RowsAffected(), "closed_heads": closed.RowsAffected(), "mapping_sha256": sumOrNone(sum)}, nil
}

// reportRunChains is the decision for the step records of a run (ADR-0068
// decision 10: run evidence is found by run id). The chain of a run is one chain
// for each run, named by the run id, which is not a number of an object, and it
// ends with the run: the switch ends every active and paused run through the
// normal path, and settling a run anchors its chain in the security audit. So no
// chain of steps needs a closing event. A run that starts after the switch
// starts a chain of its own, whose steps hold the GUIDs (project_guid,
// application_guid, shared 0433) and are hashed in the new form; the steps of
// the runs that ended before keep their numbers and the form they were hashed
// in, and they verify over the same numbers (runevidence.Record.Legacy). This
// unit reports how many chains still have steps that no anchor covers, for the
// summary, and refuses a database that lacks the storage of the new form
// (ErrNewLedgerStorageMissing).
func reportRunChains(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	exists, err := tableExists(ctx, tx, "elitea_runtime.run_step_heads")
	if err != nil || !exists {
		return map[string]any{"unanchored_run_chains": 0}, err
	}
	stored, err := newStepChainStored(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !stored {
		return nil, ErrNewLedgerStorageMissing
	}
	var open int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.run_step_heads WHERE anchored_seq < last_seq`).Scan(&open); err != nil {
		return nil, fmt.Errorf("count the run chains with no anchor: %w", err)
	}
	return map[string]any{"unanchored_run_chains": open}, nil
}
