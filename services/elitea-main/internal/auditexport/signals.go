package auditexport

// The security signal stream (ADR-0058 decision 6, story E0.8a, issue 2335):
// the rows of the signal ledger (elitea_runtime.security_signals, shared
// 0294) as a fourth relay stream, mapped to the elitea.audit.v2 envelope and
// sent to every sink with one position per chain partition.
//
// # The gate
//
// The whole signal export sits behind ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED
// (main.securitySignals.exportEnabled), default false: with it false
// Service.Run starts no signal relay, so no signal leaves on any sink and no
// signal cursor row is created. No named person is exported before the
// pseudonymous mode (E0.9) and erasure exist.
//
// # Order: the chain, not export_txid
//
// Every ledger row is appended under its partition's head lock
// (security_signal_heads ... FOR UPDATE, ledger.go), which the appending
// transaction holds until it ends. The next writer of the partition gets the
// lock only after that commit, so inside a partition (epoch, partition_seq)
// order is commit order and a committed row is never followed by a lower
// position committing later. The stream's position is therefore the chain
// position itself: last_txid holds the epoch and last_id the partition_seq
// (the cursor's two columns, compared as a pair), and a batch reads the next
// rows of the partition along the chain key (security_signals_chain_key). No
// export_txid column is needed.
//
// A new sink starts every partition that exists at the head (the newest
// position, so enabling the export does not replay history), and the
// empty-key start row is (0, 0): a partition that appears after the sink
// started is new, and is delivered from its first row. A partition whose
// head is gone (a deleted project, E0.16a) has its positions dropped, so a
// project id that comes back starts a new chain from its first row.
//
// The epoch link rows (signal_type chain.epoch_link, E0.7b) are chain
// records, not signals: they are never exported (TestLedgerReadersKnowEpochLinks).
//
// # The mapping
//
// source security_signal, event_type security_signal.<type>, the signal
// object as the ledger chained it, chain {partition, sequence, prev_hash,
// hash} of the ledger row, tenant.project_id from the partition, and the
// actor resolved for an identified sink (purpose Export): a person's
// surrogate becomes the user id, and an erased or erasure-pending person
// exports no user id (id "unknown"). Target and provenance surrogates stay
// surrogates. The chained keyed digest of the client key has no envelope
// field and is not exported. Every field is an identifier, an enumeration, a
// digest, a count or a bounded label: no content.
//
// # The client address
//
// An access.* row's clear client key (the side column) becomes
// Signal.ClientAddress through securitysignal.ExportClientAddress, in the
// form the Security Signals key address_truncation gives (truncated, the
// /24 or /48, by default; full, the key as the ledger holds it), read once
// per batch so a saved change applies from the next batch. Only the formats
// with an address field carry it (OCSF src_endpoint.ip); the elitea envelope
// never does (json:"-"). Every other type carries none, an erased person's
// rows hold no key any more, and a row whose person actor does not resolve
// for export (erased, pending erasure or withheld) carries none either.

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// StreamSecuritySignals is the cursor stream of the signal ledger.
const StreamSecuritySignals = "security_signal"

// epochLinkType is the ledger's chain record type, never exported.
const epochLinkType = "chain.epoch_link"

var signalsSpec = streamSpec{
	stream:       StreamSecuritySignals,
	partitioned:  true,
	chainOrdered: true,
	// The head of every partition is its newest chain position.
	newestSQL: `SELECT h.partition AS partition_key, h.epoch AS export_txid, h.last_seq AS id
  FROM elitea_runtime.security_signal_heads AS h`,
	rowsSQL: `
SELECT s.epoch, s.partition_seq, s.id, s.canonical, s.prev_hash, s.hash, s.client_key,
       ` + securitysignal.RowProjectSQL("s") + `
  FROM elitea_runtime.security_signals AS s
 WHERE s.partition = $4
   AND (s.epoch, s.partition_seq) > ($1::bigint, $2::bigint)
   AND s.signal_type <> '` + epochLinkType + `'
 ORDER BY s.epoch, s.partition_seq
 LIMIT $3`,
	scanWith: signalScanner,
	prepare:  resolveSignalActors,
	chain:    &signalChainSource,
}

// ensureChainCursorsSQL gives a sink its start positions on a chain-ordered
// stream ($1 stream, $2 sink names, $3 FromBeginning): the empty-key start
// row at (0, 0), and each partition with a head at its head, or at (0, 0)
// when the sink had already started (its start row exists: the partition is
// new since) or FromBeginning is set for an operator sink (never for an
// administrator or project sink, which starts at the head). The positions
// are created through the owner function of shared 0391 (positionStartSQL).
var ensureChainCursorsSQL = `
WITH heads AS (
    SELECT h.partition AS partition_key, h.epoch AS txid, h.last_seq AS id
      FROM elitea_runtime.security_signal_heads AS h
    UNION ALL
    SELECT '', 0, 0
), wanted AS MATERIALIZED (
    SELECT k.id AS sink_id, hd.partition_key,
           CASE WHEN ($3::boolean AND k.origin = 'operator') OR hd.partition_key = '' OR mark.sink_id IS NOT NULL THEN 0::bigint ELSE hd.txid END AS txid,
           CASE WHEN ($3::boolean AND k.origin = 'operator') OR hd.partition_key = '' OR mark.sink_id IS NOT NULL THEN 0::bigint ELSE hd.id END AS id
      FROM elitea_runtime.audit_export_sinks AS k
     CROSS JOIN heads AS hd
      LEFT JOIN elitea_runtime.audit_export_cursors AS mark
             ON mark.stream = $1::text AND mark.sink_id = k.id AND mark.partition_key = ''
     WHERE k.name = ANY($2::text[])
       -- A project sink holds positions on its own project's partition only
       -- (E4.13a): never the platform partition "0" or another project's.
       AND (k.origin <> 'project' OR hd.partition_key = '' OR hd.partition_key = k.project_id::text)
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_cursors AS c
                        WHERE c.stream = $1::text AND c.sink_id = k.id AND c.partition_key = hd.partition_key)
)
SELECT 1 FROM wanted AS w
 WHERE ` + positionStartSQL("$1::text", "w.sink_id", "w.partition_key", "w.txid", "w.id")

// dropGonePartitionsSQL deletes the positions of partitions whose head is
// gone ($1 stream): the project's partition was deleted (E0.16a), and an id
// that comes back starts a new chain at (1, 1). The owner function of
// shared 0392 deletes them (issue 3683): it checks itself that the head is
// gone.
const dropGonePartitionsSQL = `SELECT elitea_runtime.audit_export_release_gone_partitions($1::text)`

// NewSignalsRelay is the relay over the security signal ledger: each signal
// goes to every sink as a security_signal event, with one position per sink
// and chain partition, partitions served round robin. Service.Run starts it
// only with ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED set, and each pass serves
// only the sinks whose signal switch is on (signals_switch.go).
func NewSignalsRelay(db DB, cfg AuditEventsConfig) (*AuditEventsRelay, error) {
	relay, err := newTableRelay(db, cfg, signalsSpec)
	if err != nil {
		return nil, err
	}
	relay.gate = newSignalGate(cfg.SignalsVariable)
	relay.gate.environmentOnly = cfg.Provider != nil
	return relay, nil
}

// signalScanner reads the address form once for the batch and scans its
// rows with it.
func signalScanner(ctx context.Context, db RowQuerier) (func(pgx.Rows) ([]Event, []position, error), error) {
	full, err := exportFullAddresses(ctx, db)
	if err != nil {
		return nil, err
	}
	return func(rows pgx.Rows) ([]Event, []position, error) { return scanSignalRows(rows, full) }, nil
}

// signalSettingSQL reads one stored key of the Security Signals section.
const signalSettingSQL = `SELECT value FROM centry.platform_config WHERE section = $1 AND key = $2`

// exportFullAddresses reports whether the Security Signals key
// address_truncation is full: the saved value, else the chart's boot
// default, else truncated. A value the save path would refuse reads as the
// default. A database without the configuration table reads the default; any
// other error fails the batch, so a full setting is never read as truncated
// or the reverse by accident.
func exportFullAddresses(ctx context.Context, db RowQuerier) (bool, error) {
	values := platformconfig.Values{}
	var raw []byte
	err := db.QueryRow(ctx, signalSettingSQL, signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsAddressTruncation).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows), platformconfig.UndefinedTable(err):
	case err != nil:
		return false, fmt.Errorf("read the address truncation setting: %w", err)
	default:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			values[signalconfig.KeySecuritySignalsAddressTruncation] = decoded
		}
	}
	return signalconfig.SecuritySignalSettingsFromValues(values).AddressTruncation == signalconfig.AddressFull, nil
}

func scanSignalRows(rows pgx.Rows, fullAddress bool) ([]Event, []position, error) {
	defer rows.Close()
	var (
		events    []Event
		positions []position
	)
	for rows.Next() {
		var (
			epoch, seq, id int64
			canonical      []byte
			prev, hash     []byte
			clientKey      *string
			project        uuid.UUID
		)
		if err := rows.Scan(&epoch, &seq, &id, &canonical, &prev, &hash, &clientKey, &project); err != nil {
			return nil, nil, err
		}
		row := SignalRow{ID: id, Canonical: canonical, PrevHash: prev, Hash: hash, FullAddress: fullAddress, Project: project}
		if clientKey != nil {
			row.ClientKey = *clientKey
		}
		event, err := FromSignalRow(row)
		if err != nil {
			// A ledger row is validated and chained when it is written, so
			// this is a corrupted row: the partition waits (the lag alert
			// shows it) rather than skip evidence.
			return nil, nil, err
		}
		events = append(events, event)
		positions = append(positions, position{txid: epoch, id: seq})
	}
	return events, positions, rows.Err()
}

// SignalRow is one ledger row as the export reads it: the chained form, the
// chain links, and the clear client key side column ("" when NULL) with
// the address form to export it in.
type SignalRow struct {
	ID        int64
	Canonical []byte
	PrevHash  []byte
	Hash      []byte
	// ClientKey is the ledger's clear client key; it reaches the event only
	// as Signal.ClientAddress (never serialised in the envelope).
	ClientKey string
	// FullAddress is address_truncation == full.
	FullAddress bool
	// Project is the project a row of the old form belongs to: the GUID that the
	// switch closed its partition to (the nil GUID for the platform). A row of
	// the new form names its project itself and ignores this.
	Project uuid.UUID
}

// SignalOutcome is the envelope outcome of a disposition: deny for a
// control that stopped or refused the action, allow for one that let it
// through (changed or marked), unknown for an observation.
func SignalOutcome(d securitysignal.Disposition) string {
	switch d {
	case securitysignal.DispositionBlocked, securitysignal.DispositionRejected, securitysignal.DispositionThrottled,
		securitysignal.DispositionSuspended, securitysignal.DispositionErrorClosed, securitysignal.DispositionApprovalRequired:
		return OutcomeDeny
	case securitysignal.DispositionMasked, securitysignal.DispositionFlagged, securitysignal.DispositionWarned,
		securitysignal.DispositionErrorOpen:
		return OutcomeAllow
	default:
		return OutcomeUnknown
	}
}

// FromSignalRow maps one ledger row to the envelope. A person actor keeps
// its surrogate here; the relay resolves it (resolveSignalActors).
func FromSignalRow(row SignalRow) (Event, error) {
	c, err := securitysignal.DecodeCanonical(row.Canonical)
	if err != nil {
		return Event{}, fmt.Errorf("security signal row %d: decode the chained form: %w", row.ID, err)
	}
	if c.EventID == "" || c.Signal.Type == "" {
		return Event{}, fmt.Errorf("security signal row %d: not a security signal chained form", row.ID)
	}
	if len(row.PrevHash) != 32 || len(row.Hash) != 32 {
		return Event{}, fmt.Errorf("security signal row %d: malformed chain links", row.ID)
	}
	signal, err := envelopeSignal(c.Signal)
	if err != nil {
		return Event{}, fmt.Errorf("security signal row %d: %w", row.ID, err)
	}
	signal.ClientAddress = securitysignal.ExportClientAddress(c.Signal.Type, row.ClientKey, row.FullAddress)
	// A row of the new form names its project by GUID; a row of the old form
	// names a number, which a receiver is not given: its project is the GUID
	// the switch closed its partition to.
	project := row.Project
	if !c.Legacy() {
		parsed, err := uuid.Parse(c.ProjectGUID)
		if err != nil {
			return Event{}, fmt.Errorf("security signal row %d: project_guid: %w", row.ID, err)
		}
		project = parsed
	}
	actor := Actor{Type: c.Actor.Type, ID: c.Actor.ID, Role: c.Actor.Role}
	if actor.Type == "" {
		actor.Type = "unknown"
	}
	if actor.ID == "" {
		actor.ID = "unknown"
	}
	var target *Target
	if c.Target != nil && (c.Target.Type != "" || c.Target.ID != "" || c.Target.ReleaseID != "") {
		target = &Target{Type: c.Target.Type, ID: c.Target.ID, ReleaseID: c.Target.ReleaseID}
	}
	var correlation *Correlation
	if c.Correlation != nil && (c.Correlation.CorrelationID != "" || c.Correlation.ConversationID != "" || c.Correlation.TraceID != "") {
		correlation = &Correlation{
			CorrelationID: c.Correlation.CorrelationID, ConversationID: c.Correlation.ConversationID, TraceID: c.Correlation.TraceID,
		}
	}
	return Event{
		Schema:      SchemaVersion,
		EventID:     c.EventID,
		Time:        c.Time,
		Source:      SourceSecuritySignal,
		EventType:   string(SourceSecuritySignal) + "." + c.Signal.Type,
		Signal:      signal,
		Tenant:      TenantOfGUID(project),
		Actor:       actor,
		Action:      c.Signal.Type,
		Target:      target,
		Outcome:     SignalOutcome(c.Signal.Disposition),
		Correlation: correlation,
		Chain: &Chain{
			Partition: c.Partition,
			Sequence:  c.PartitionSeq,
			PrevHash:  hex.EncodeToString(row.PrevHash),
			Hash:      hex.EncodeToString(row.Hash),
		},
		Details: struct{}{},
		ref:     string(SourceSecuritySignal) + ":" + strconv.FormatInt(row.ID, 10),
	}, nil
}

// envelopeSignal copies the chained signal into the envelope's signal
// object. The two share their JSON names (TestEveryLedgerSignalFieldIsAnEnvelopeField
// in internal/securitysignal holds them equal), so a JSON copy carries every
// field and drops none silently: an unknown field fails the copy.
func envelopeSignal(s securitysignal.Signal) (*Signal, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("encode the signal: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var out Signal
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("map the signal: %w", err)
	}
	return &out, nil
}

// personActor reports an actor type whose id is a subject surrogate.
func personActor(actorType string) bool { return actorType == "user" || actorType == "principal" }

// resolveSignalActors replaces each person actor's surrogate by the user
// id, for an identified sink (purpose Export). A surrogate that resolves to
// nobody for export (never issued, erased, or pending erasure) exports no
// user id: the id becomes "unknown", and the event exports no client
// address either, so a person the export may not name is not traced by
// their address. A database failure fails the batch.
func resolveSignalActors(ctx context.Context, db RowQuerier, events []Event) error {
	resolved := map[string]string{}
	for i := range events {
		actor := &events[i].Actor
		if !personActor(actor.Type) {
			continue
		}
		if actor.ID == "unknown" {
			dropClientAddress(&events[i])
			continue
		}
		surrogate := actor.ID
		id, ok := resolved[actor.ID]
		if !ok {
			userID, err := securitysignal.Resolve(ctx, db, actor.ID, securitysignal.PurposeExport)
			switch {
			case errors.Is(err, securitysignal.ErrSubjectNotFound):
				id = "unknown"
			case err != nil:
				return fmt.Errorf("resolve the actor of %s: %w", events[i].Ref(), err)
			default:
				id = strconv.FormatInt(userID, 10)
			}
			resolved[actor.ID] = id
		}
		actor.ID = id
		if id == "unknown" {
			dropClientAddress(&events[i])
		} else {
			actor.subject = surrogate
		}
	}
	return nil
}

func dropClientAddress(e *Event) {
	if e.Signal != nil {
		e.Signal.ClientAddress = ""
	}
}
