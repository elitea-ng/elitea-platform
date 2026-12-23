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
// that hold the new chain, and the writers of its events, are not in this file.
// The closing event names the chain; it does not create it. While the storage
// of the new chains does not exist (newChainStored), the event says
// "not_started" and names no chain, so no old chain ends at nothing.
//
// # What a hold covers
//
// A hold keeps the number next to the GUID. The readers of the retention jobs
// compare the number only, so a hold covers old evidence only. They match the
// GUID with the story that writes the new chain. The mapping file is the join
// for the eight frozen copies: keep it as long as the evidence.
//
// # What is not closed here
//
// The step records of a run (one chain per run) end with the run, and the switch
// ends every open run through the normal path, which anchors the chain in the
// security audit. The ledger of security signals has its own epoch links, which
// need the signing key of the checkpoints; the command does not hold it.

import (
	"context"
	"errors"
	"fmt"
	"strconv"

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
	adminChainEventType = "admin_task"
)

// ErrAuditOutboxPending refuses a start while events of the security audit
// have not been delivered.
var ErrAuditOutboxPending = errors.New("guidswitch: events of the security audit wait in the outbox")

const auditOutboxTable = "elitea_runtime.security_audit_outbox"

// CheckAuditOutbox reads the outbox of the security audit and refuses when a row
// is not yet in the durable store, or not yet taken by the exporter. It changes
// nothing.
func CheckAuditOutbox(ctx context.Context, db rowQuerier) error {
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
	return checkAuditExportCursors(ctx, db)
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

// newChainStored says whether the storage of the new chains exists. The column
// project_guid of centry.audit_events is what the migration of the new chains
// adds. Until then a closing event must not point at a chain that nothing writes.
func newChainStored(ctx context.Context, db rowQuerier) (bool, error) {
	var found bool
	err := db.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.columns
                WHERE table_schema = 'centry' AND table_name = 'audit_events' AND column_name = 'project_guid')`).Scan(&found)
	return found, err
}

const chainNotStarted = "not_started"

// keptNumberColumns are the columns of the list that keep their number
// (on_deleted keep-number). A test compares this with the list.
var keptNumberColumns = []string{
	"shared elitea_lifecycle.application_releases.definition $..application_id",
	"shared elitea_lifecycle.application_releases.definition $..configuration_project_id",
	"shared elitea_lifecycle.application_releases.definition $..model_project_id",
	"shared elitea_lifecycle.application_releases.definition $..project_id",
	"shared elitea_lifecycle.application_releases.definition $..toolkit_id",
	"shared elitea_runtime.db_action_rule_audit.rule_json $.project_id",
	"shared elitea_runtime.http_action_rule_audit.rule_json $.project_id",
	"shared elitea_runtime.legal_holds.agent_id",
	"shared elitea_runtime.legal_holds.project_id",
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
			`ALTER TABLE ` + legalHoldsTable + ` ADD COLUMN IF NOT EXISTS project_guid uuid, ADD COLUMN IF NOT EXISTS agent_guid uuid`,
			`COMMENT ON COLUMN ` + legalHoldsTable + `.project_guid IS 'ADR-0068: the GUID of the project of the hold. project_id keeps the old number, as evidence, and is what holds old audit rows.'`,
			`COMMENT ON COLUMN ` + legalHoldsTable + `.agent_guid IS 'ADR-0068: the GUID of the agent of the hold. agent_id keeps the old number, as evidence.'`,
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
		var total, withoutProject int64
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE project_id IS NOT NULL AND project_guid IS NULL) FROM `+legalHoldsTable).Scan(&total, &withoutProject); err != nil {
			return nil, err
		}
		return map[string]any{"holds": total, "project_guids": projects.RowsAffected(), "agent_guids": agents.RowsAffected(), "holds_of_deleted_projects": withoutProject}, nil
	}}}, nil
}

/* ── the closing events ────────────────────────────────────────────────── */

type auditClosingStep struct{}

func (auditClosingStep) Name() string { return "audit-closing" }

func (auditClosingStep) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{
		{Key: "admin-chain", Group: groupShared, Run: closeAdminChain},
		{Key: "security-chain", Group: groupShared, Run: closeSecurityChains},
	}, nil
}

// MappingSHA256 is the SHA-256 of the mapping file, as the export step recorded
// it. It is "" when the run wrote no file.
func MappingSHA256(ctx context.Context, db rowQuerier) (string, error) {
	var sum *string
	err := db.QueryRow(ctx, `SELECT detail->>'sha256' FROM elitea_switch.progress WHERE step = 'export' AND unit = 'file'`).Scan(&sum)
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

// closeAdminChain adds one row to centry.audit_events. The trigger of the table
// chains it, so the old chain verifies up to and with this row.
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
	next := chainNotStarted
	if stored {
		next = NilGUID
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO centry.audit_events (event_type, action, entity_type, entity_name, reason_code, reason, is_error)
VALUES ($1, $2, $3, $4, $5, $6, false)`,
		adminChainEventType, ClosingAction, ClosingResourceType, next, ClosingReasonCode,
		"new_chain:"+next+" mapping_sha256:"+sumOrNone(sum)); err != nil {
		return nil, fmt.Errorf("close the admin audit chain: %w", err)
	}
	return map[string]any{"closed": true, "new_chain": next, "mapping_sha256": sumOrNone(sum)}, nil
}

// closeSecurityChains appends one closing event to every partition of the
// security audit that holds an event. A project that no longer exists has no new
// chain, and its event says so.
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
	type partition struct {
		number int64
		next   string
	}
	var partitions []partition
	rows, err := tx.Query(ctx, `
SELECT h.partition_key, m.guid::text
  FROM elitea_runtime.security_audit_heads h
  LEFT JOIN elitea_switch.guid_map m ON m.kind = $1 AND h.partition_key ~ '^[0-9]{1,18}$' AND m.project_id = h.partition_key::bigint AND m.old_id = h.partition_key::bigint
 WHERE h.last_seq > 0
 ORDER BY h.partition_key`, KindProject)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of the security audit: %w", err)
	}
	for rows.Next() {
		var p partition
		var guid *string
		var key string
		if err := rows.Scan(&key, &guid); err != nil {
			rows.Close()
			return nil, err
		}
		// The check allows 19 digits, which can be more than an int64. Such a
		// key cannot be a project, so it gets no new chain and no stop.
		number, parseErr := strconv.ParseInt(key, 10, 64)
		if parseErr != nil {
			number = -1
		}
		p.number = number
		switch {
		case !stored:
			p.next = chainNotStarted
		case parseErr != nil:
			p.next = noNewChain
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
	appender, err := securityaudit.NewPostgresAppender(closingSource)
	if err != nil {
		return nil, err
	}
	for _, p := range partitions {
		if p.number < 0 {
			continue // not a project; nothing can be appended with this key
		}
		event := securityaudit.SecurityEvent{
			Type:            securityaudit.TypeConfigChanged,
			TenantProjectID: p.number,
			Action:          ClosingAction,
			Effect:          securityaudit.EffectAllow,
			PrincipalRef:    closingPrincipal,
			ResourceType:    ClosingResourceType,
			ResourceID:      p.next,
			Reasons:         []string{ClosingReasonCode, "old_chain:" + strconv.FormatInt(p.number, 10), "new_chain:" + p.next, "mapping_sha256:" + sumOrNone(sum)},
		}
		if err := appender.Append(ctx, tx, event); err != nil {
			return nil, fmt.Errorf("close the security audit chain of partition %d: %w", p.number, err)
		}
	}
	return map[string]any{"closed": len(partitions), "mapping_sha256": sumOrNone(sum)}, nil
}
