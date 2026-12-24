package auditexport

// The signed link row of a chain re-anchor and its export (ADR-0058 section 6
// "Export sinks", re-anchor; story E4.15a, issue 2571).
//
// After a chain break the export keeps sending and marks every later event
// of the partition with chain.status (chaincheck.go). An operator who has
// seen the break re-anchors the partition (reanchor.go): a row of
// elitea_runtime.audit_chain_links, signed with the checkpoint key, says
// which break it acknowledges and from which position the chain is accepted
// again. Events from the break to that position stay marked; events after it
// carry no status.
//
// The link is exported as a chain.link event to every sink, ahead of the
// position's next batch and stamped with the sink's delivery_seq like any
// event; a filter never removes it (Filter.Admits). Each cursor keeps the
// last link it settled (last_link_id, shared 0352).
//
// # The signed bytes
//
// LinkMessage: the domain label elitea.audit.v1/chain.link, then these
// fields in this order, each as a 4-byte big-endian length and its UTF-8
// bytes (an absent field is length 0): source, partition, epoch (the
// break's ledger epoch, security_signal only), break_sequence,
// acknowledged_epoch (security_signal only), acknowledged_at_sequence,
// reason, time, key_id. Numbers are decimal ASCII. The acknowledger is NOT
// signed: a pseudonymous sink receives a pseudonym in its place, so the
// receiver could not verify it; the audit trail names the person. The
// signature is made once, when the link is written, so every sink receives
// the same bytes. The golden vector is
// libs/jsonschema/audit/v2/fixtures/chain_link_signature.golden.json.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// LinkDomain starts every link's signed bytes, so a link signature can never
// be read as a checkpoint or an epoch link made with the same key.
const LinkDomain = chainlink.Domain

// EventTypeChainLink is the event type (and action) of an exported link.
const EventTypeChainLink = "chain.link"

// ChainLinkDetails are the details of a chain.link event. epoch and
// acknowledged_epoch are set on the security_signal stream only.
type ChainLinkDetails struct {
	Partition              string `json:"partition"`
	Epoch                  *int64 `json:"epoch,omitempty"`
	BreakSequence          int64  `json:"break_sequence"`
	AcknowledgedEpoch      *int64 `json:"acknowledged_epoch,omitempty"`
	AcknowledgedAtSequence int64  `json:"acknowledged_at_sequence"`
	// AcknowledgedBy is the person who re-anchored: the user id on an
	// identified sink, the pseudonym on a pseudonymous one, "unknown" once
	// erased.
	AcknowledgedBy string `json:"acknowledged_by"`
	Reason         string `json:"reason"`
	KeyID          string `json:"key_id"`
	Signature      string `json:"signature"`

	// subject is the acknowledger's surrogate, for the identity sink; never
	// sent.
	subject string
}

// linkNamespace derives link event ids: one id per link row, the same on
// every sink and every re-send.
var linkNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:elitea:audit:chain.link"))

// LinkMessage is the byte string a link's signature covers. d.Signature and
// d.AcknowledgedBy are not covered. It is chainlink.Message, which the
// stored-chain verifiers check the link row with.
func LinkMessage(source Source, at string, d ChainLinkDetails) []byte {
	return chainlink.Message(chainlink.Fields{
		Source: string(source), Partition: d.Partition, Epoch: d.Epoch, BreakSequence: d.BreakSequence,
		AcknowledgedEpoch: d.AcknowledgedEpoch, AcknowledgedAtSequence: d.AcknowledgedAtSequence,
		Reason: d.Reason, Time: at, KeyID: d.KeyID,
	})
}

// VerifyLink checks a chain.link event's signature against the published
// public keys, as a receiver does.
func VerifyLink(publicKeys []keys.PublicKey, e Event, d ChainLinkDetails) error {
	sig, err := base64.StdEncoding.DecodeString(d.Signature)
	if err != nil {
		return keys.ErrBadSignature
	}
	return keys.Verify(publicKeys, LinkMessage(e.Source, e.Time, d), keys.Signature{KeyID: d.KeyID, Bytes: sig})
}

// signNamingKey signs message(keyID) where the key id is covered by the
// signature: it signs once to learn the current key id, then the message
// that names it, and once more if the key rotated in between.
func signNamingKey(signer CheckpointSigner, message func(keyID string) []byte) (keys.Signature, error) {
	if signer == nil {
		return keys.Signature{}, keys.ErrKeyMissing
	}
	probe, err := signer.Sign(message(""))
	if err != nil {
		return keys.Signature{}, err
	}
	sig, err := signer.Sign(message(probe.KeyID))
	if err != nil {
		return keys.Signature{}, err
	}
	if sig.KeyID == probe.KeyID {
		return sig, nil
	}
	again, err := signer.Sign(message(sig.KeyID))
	if err != nil {
		return keys.Signature{}, err
	}
	if again.KeyID != sig.KeyID {
		return keys.Signature{}, errors.New("the signing key changed while signing")
	}
	return again, nil
}

// chainLink is one row of elitea_runtime.audit_chain_links.
type chainLink struct {
	id                  int64
	stream, partition   string
	sinceEpoch, breakAt int64
	ackEpoch, ackAt     int64
	surrogate           string
	reason, keyID       string
	signature           []byte
	createdAt           time.Time
}

// linkTime is the envelope time of a link: its stored created_at, which the
// signature covers.
func linkTime(at time.Time) string { return chainlink.TimeOf(at) }

// details is the link's signed details, without the acknowledger.
func (l chainLink) details() ChainLinkDetails {
	d := ChainLinkDetails{
		Partition: l.partition, BreakSequence: l.breakAt, AcknowledgedAtSequence: l.ackAt,
		Reason: l.reason, KeyID: l.keyID,
	}
	if l.stream == StreamSecuritySignals {
		since, ack := l.sinceEpoch, l.ackEpoch
		d.Epoch, d.AcknowledgedEpoch = &since, &ack
	}
	return d
}

// event is the chain.link event of l. acknowledgedBy is what an identified
// sink receives (the user id, or "unknown"); the surrogate stays on the
// details for the identity sink.
func (l chainLink) event(acknowledgedBy string) Event {
	source := checkpointSources[l.stream]
	d := l.details()
	d.AcknowledgedBy = acknowledgedBy
	d.Signature = base64.StdEncoding.EncodeToString(l.signature)
	if l.surrogate != "" && acknowledgedBy != unknownID {
		d.subject = l.surrogate
	}
	return Event{
		Schema:    SchemaVersion,
		EventID:   uuid.NewSHA1(linkNamespace, []byte(l.stream+":"+l.partition+":"+strconv.FormatInt(l.id, 10))).String(),
		Time:      linkTime(l.createdAt),
		Source:    source,
		EventType: EventTypeChainLink,
		Actor:     Actor{Type: "system", ID: CheckpointActorID},
		Action:    EventTypeChainLink,
		Outcome:   OutcomeSuccess,
		Details:   d,
		ref:       l.stream + ":link:" + strconv.FormatInt(l.id, 10),
	}
}

// maxLinksPerBatch bounds the links sent ahead of one batch; the rest go
// ahead of the next.
const maxLinksPerBatch = 100

// pendingLinksSQL reads the links of a stream above a sink's last one ($1
// stream, $2 chain partition or NULL for every partition, $3 last link id,
// $4 limit, $5 the project a project sink is scoped to or the nil GUID). A project
// sink on run_steps reads only the links of its project's runs
// (run_step_heads.project_id, E4.13a).
const pendingLinksSQL = `
SELECT id, partition_key, since_epoch, break_sequence, acknowledged_at_epoch, acknowledged_at_sequence,
       acknowledged_by_surrogate::text, reason, key_id, signature, created_at
  FROM elitea_runtime.audit_chain_links
 WHERE stream = $1 AND ($2::text IS NULL OR partition_key = $2::text) AND id > $3
   AND ($5::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR (stream = 'run_steps' AND EXISTS (
        SELECT 1 FROM elitea_runtime.run_step_heads h
         WHERE 'run:' || h.run_id = audit_chain_links.partition_key AND h.project_id = $5::uuid)))
 ORDER BY id
 LIMIT $4`

// readLinks reads the links a position has not settled, and resolves each
// acknowledger for an identified sink (an erased person is "unknown").
// partition nil reads every partition of the stream (run_steps, whose one
// position covers every run chain). project is the project a project sink
// is scoped to (the zero id: none): it then reads only the links of its project's
// runs, and on the other streams of one position none (the global
// admin_audit chain is checked by the platform, ADR-0058 section 6).
func readLinks(ctx context.Context, db DB, stream string, partition *string, after int64, project objectids.ProjectID) ([]chainLink, []Event, error) {
	rows, err := db.Query(ctx, pendingLinksSQL, stream, partition, after, maxLinksPerBatch, project)
	if err != nil {
		return nil, nil, fmt.Errorf("read chain links: %w", err)
	}
	return collectLinks(ctx, db, stream, rows)
}

// pendingSinkLinksSQL reads, in one query, the links of a stream above each
// of one sink's positions on it ($1 stream, $2 sink id, $3 limit): the
// security_audit delivery has a position per tenant project, so reading
// them partition by partition would cost a query per project on every send.
const pendingSinkLinksSQL = `
SELECT l.id, l.partition_key, l.since_epoch, l.break_sequence, l.acknowledged_at_epoch, l.acknowledged_at_sequence,
       l.acknowledged_by_surrogate::text, l.reason, l.key_id, l.signature, l.created_at
  FROM elitea_runtime.audit_chain_links l
  JOIN elitea_runtime.audit_export_cursors c
    ON c.stream = l.stream AND c.partition_key = l.partition_key AND c.sink_id = $2::uuid
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE l.stream = $1 AND l.id > c.last_link_id AND ` + ownPartitionSQL + `
 ORDER BY l.id
 LIMIT $3`

// readSinkLinks reads the links none of a sink's positions on stream has
// settled, across its partitions, oldest first.
func readSinkLinks(ctx context.Context, db DB, stream, sinkID string) ([]chainLink, []Event, error) {
	rows, err := db.Query(ctx, pendingSinkLinksSQL, stream, sinkID, maxLinksPerBatch)
	if err != nil {
		return nil, nil, fmt.Errorf("read chain links: %w", err)
	}
	return collectLinks(ctx, db, stream, rows)
}

// collectLinks scans link rows and builds their events, resolving each
// acknowledger.
func collectLinks(ctx context.Context, db DB, stream string, rows pgx.Rows) ([]chainLink, []Event, error) {
	links, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (chainLink, error) {
		var l chainLink
		err := row.Scan(&l.id, &l.partition, &l.sinceEpoch, &l.breakAt, &l.ackEpoch, &l.ackAt,
			&l.surrogate, &l.reason, &l.keyID, &l.signature, &l.createdAt)
		l.stream = stream
		return l, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read chain links: %w", err)
	}
	events := make([]Event, len(links))
	for i, l := range links {
		by := unknownID
		if l.surrogate != "" {
			userID, err := securitysignal.Resolve(ctx, db, l.surrogate, securitysignal.PurposeExport)
			switch {
			case errors.Is(err, securitysignal.ErrSubjectNotFound):
			case err != nil:
				return nil, nil, fmt.Errorf("resolve the acknowledger of chain link %d: %w", l.id, err)
			default:
				by = strconv.FormatInt(userID, 10)
			}
		}
		events[i] = l.event(by)
	}
	return links, events, nil
}

// linkPartition is the chain partition whose links a position receives: the
// position's own on a partitioned stream, every one (nil) on the streams of
// one position: run_steps (every run's chain) and admin_audit ("0" and the
// chain it is closed to after the switch, ADR-0068; the links of a chain a
// sink has not reached yet are ahead of it, as those of a run are).
func linkPartition(_ string, partitioned bool, position string) *string {
	if partitioned {
		return &position
	}
	return nil
}

// withProjectTenant names project as the tenant of a project sink's link
// events (E4.13a). A link carries no tenant of its own; the links a project
// sink reads are its own project's chains' (pendingLinksSQL,
// pendingSinkLinksSQL), and it says so as its checkpoints do. The zero id
// (not a project sink, or an unusable record) changes nothing; an unusable
// record is never served links (the relay does not read them), as it is never
// served events.
func withProjectTenant(events []Event, project objectids.ProjectID) {
	if !project.Valid() {
		return
	}
	for i := range events {
		p := project
		events[i].Tenant.ProjectID = &p
	}
}
