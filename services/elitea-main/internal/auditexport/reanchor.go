package auditexport

// The chain re-anchor (ADR-0058 section 6 "Export sinks", re-anchor; story
// E4.15a, issue 2571).
//
// Reanchor acknowledges the open break of one stream partition at a position
// between the break and the partition's head. In one transaction it inserts
// the signed link row, records the acknowledgement on the chain state row,
// and appends a config.changed security audit event marked with the
// detection-weakening change chain_reanchored, from which the audit observer
// raises platform.control_disabled (a floor type) in the same transaction.
// The signature is made first, with the checkpoint key through
// CheckpointSigner: a missing key refuses the re-anchor and writes nothing.
//
// The export then sends the link ahead of the position's next batch
// (chainlink.go) and stops marking events after the acknowledged position
// (chaincheck.go). A new break after it is a new chain state row: it is
// marked and raises platform.chain_broken again.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// Refusals of Reanchor. Each one writes nothing.
var (
	ErrReanchorIncomplete     = errors.New("auditexport: the re-anchor service needs a database")
	ErrReanchorNoActor        = errors.New("a re-anchor needs the acting user")
	ErrReanchorReasonRequired = errors.New("a re-anchor needs a reason")
	ErrReanchorReasonTooLong  = errors.New("the re-anchor reason is too long")
	ErrReanchorUnknownStream  = errors.New("the stream has no export chain")
	ErrReanchorNoOpenBreak    = errors.New("the partition has no open chain break")
	ErrReanchorOutOfRange     = errors.New("the acknowledged position is not between the break and the chain head")
	ErrReanchorKeyMissing     = errors.New("the checkpoint signing key is missing; a re-anchor cannot be signed")
)

// MaxReanchorReasonLength bounds the stated reason, in characters (the
// column allows 500 bytes, so the bound is checked in bytes too).
const MaxReanchorReasonLength = 500

// ActionChainReanchored is the action of the re-anchor's config.changed
// security audit event.
const ActionChainReanchored = "audit_export.chain.reanchored"

// chainResourceType is the resource type of that event; its id is
// "<stream>:<partition>".
const chainResourceType = "audit_export_chain"

// ReanchorRequest is one re-anchor. AcknowledgedEpoch is the signal ledger
// epoch of the acknowledged position (security_signal only; 0 takes the
// break's epoch).
type ReanchorRequest struct {
	Stream               string
	Partition            string
	AcknowledgedEpoch    int64
	AcknowledgedSequence int64
	Reason               string
	ActorUserID          objectids.UserID
}

// ChainLinkRecord is a written link, as the route answers it.
type ChainLinkRecord struct {
	ID                     int64
	Stream                 string
	Partition              string
	SinceEpoch             int64
	BreakSequence          int64
	AcknowledgedAtEpoch    int64
	AcknowledgedAtSequence int64
	KeyID                  string
	CreatedAt              time.Time
}

// ReanchorService writes re-anchors and reads the chain state.
type ReanchorService struct {
	DB TxBeginner
	// Signer signs the link with the checkpoint key (keys.Set.Signer());
	// nil refuses every re-anchor with ErrReanchorKeyMissing.
	Signer CheckpointSigner
	// Appender defaults to securityaudit.NewPostgresAppender("elitea-main").
	Appender auditAppender
	now      func() time.Time
}

// chainHeadSQL reads a partition's chain head (epoch, sequence) per stream
// ($1 the chain partition). No row: an empty chain.
var chainHeadSQL = map[string]string{
	StreamAdminAudit: `SELECT 0::bigint, last_seq FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = $1`,
	StreamRunSteps: `SELECT 0::bigint, coalesce(max(seq), 0)::bigint FROM elitea_runtime.run_steps
	                  WHERE $1 LIKE 'run:%' AND run_id = substr($1, 5)`,
	StreamSecurityAudit:   `SELECT 0::bigint, last_seq FROM elitea_runtime.security_audit_heads WHERE partition_key = $1`,
	StreamSecuritySignals: `SELECT epoch, last_seq FROM elitea_runtime.security_signal_heads WHERE partition = $1`,
}

// openBreakSQL locks the partition's earliest open break ($1 stream, $2
// partition).
const openBreakSQL = `
SELECT since_epoch, broken_since_sequence
  FROM elitea_runtime.audit_export_chain_state
 WHERE stream = $1 AND partition_key = $2 AND status = 'broken' AND acknowledged_at_sequence IS NULL
 ORDER BY since_epoch, broken_since_sequence
 LIMIT 1
   FOR UPDATE`

const insertLinkSQL = `
INSERT INTO elitea_runtime.audit_chain_links
       (stream, partition_key, since_epoch, break_sequence, acknowledged_at_epoch, acknowledged_at_sequence,
        acknowledged_by_surrogate, reason, key_id, signature, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::uuid, $8, $9, $10, $11)
RETURNING id`

const acknowledgeBreakSQL = `
UPDATE elitea_runtime.audit_export_chain_state
   SET acknowledged_at_epoch = $5, acknowledged_at_sequence = $6, link_id = $7
 WHERE stream = $1 AND partition_key = $2 AND status = 'broken'
   AND since_epoch = $3 AND broken_since_sequence = $4 AND acknowledged_at_sequence IS NULL`

// Reanchor acknowledges the open break of req's partition at the requested
// position. Every refusal writes nothing.
func (s *ReanchorService) Reanchor(ctx context.Context, req ReanchorRequest) (ChainLinkRecord, error) {
	if s == nil || s.DB == nil {
		return ChainLinkRecord{}, ErrReanchorIncomplete
	}
	if !req.ActorUserID.Valid() {
		return ChainLinkRecord{}, ErrReanchorNoActor
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" {
		return ChainLinkRecord{}, ErrReanchorReasonRequired
	}
	if utf8.RuneCountInString(req.Reason) > MaxReanchorReasonLength || len(req.Reason) > MaxReanchorReasonLength {
		return ChainLinkRecord{}, ErrReanchorReasonTooLong
	}
	source, known := checkpointSources[req.Stream]
	headSQL, chained := chainHeadSQL[req.Stream]
	if !known || !chained {
		return ChainLinkRecord{}, ErrReanchorUnknownStream
	}
	if req.Stream != StreamSecuritySignals && req.AcknowledgedEpoch != 0 {
		return ChainLinkRecord{}, ErrReanchorOutOfRange
	}
	appender, err := s.appender()
	if err != nil {
		return ChainLinkRecord{}, err
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	var out ChainLinkRecord
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var sinceEpoch, breakAt int64
		err := tx.QueryRow(ctx, openBreakSQL, req.Stream, req.Partition).Scan(&sinceEpoch, &breakAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReanchorNoOpenBreak
		}
		if err != nil {
			return fmt.Errorf("read the open break: %w", err)
		}
		var headEpoch, headAt int64
		err = tx.QueryRow(ctx, headSQL, req.Partition).Scan(&headEpoch, &headAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReanchorOutOfRange
		}
		if err != nil {
			return fmt.Errorf("read the chain head: %w", err)
		}
		ackEpoch := req.AcknowledgedEpoch
		if ackEpoch == 0 {
			ackEpoch = sinceEpoch
		}
		ack := chainKey{epoch: ackEpoch, seq: req.AcknowledgedSequence}
		if req.AcknowledgedSequence < 1 || ack.before(chainKey{epoch: sinceEpoch, seq: breakAt}) ||
			(chainKey{epoch: headEpoch, seq: headAt}).before(ack) {
			return ErrReanchorOutOfRange
		}

		// Sign before anything is written: a missing key refuses here.
		at := now().UTC().Truncate(time.Microsecond)
		link := chainLink{
			stream: req.Stream, partition: req.Partition, sinceEpoch: sinceEpoch, breakAt: breakAt,
			ackEpoch: ackEpoch, ackAt: req.AcknowledgedSequence, reason: req.Reason, createdAt: at,
		}
		sig, err := signNamingKey(s.Signer, func(keyID string) []byte {
			d := link.details()
			d.KeyID = keyID
			return LinkMessage(source, linkTime(at), d)
		})
		if errors.Is(err, keys.ErrKeyMissing) {
			return ErrReanchorKeyMissing
		}
		if err != nil {
			return fmt.Errorf("sign the chain link: %w", err)
		}
		link.keyID, link.signature = sig.KeyID, sig.Bytes

		surrogate, err := securitysignal.SurrogateFor(ctx, tx, req.ActorUserID)
		if err != nil {
			return fmt.Errorf("the acknowledger's subject surrogate: %w", err)
		}
		if _, err := uuid.Parse(surrogate); err != nil {
			return fmt.Errorf("the acknowledger's subject surrogate: %w", err)
		}
		link.surrogate = surrogate

		if err := tx.QueryRow(ctx, insertLinkSQL, link.stream, link.partition, link.sinceEpoch, link.breakAt,
			link.ackEpoch, link.ackAt, link.surrogate, link.reason, link.keyID, link.signature, link.createdAt).Scan(&link.id); err != nil {
			return fmt.Errorf("insert the chain link: %w", err)
		}
		tag, err := tx.Exec(ctx, acknowledgeBreakSQL, req.Stream, req.Partition, sinceEpoch, breakAt, ackEpoch, req.AcknowledgedSequence, link.id)
		if err != nil {
			return fmt.Errorf("acknowledge the break: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return ErrReanchorNoOpenBreak
		}
		event := reanchorEvent(req, link)
		if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
			return fmt.Errorf("append the audit event: %w", err)
		}
		out = ChainLinkRecord{
			ID: link.id, Stream: link.stream, Partition: link.partition, SinceEpoch: link.sinceEpoch,
			BreakSequence: link.breakAt, AcknowledgedAtEpoch: link.ackEpoch, AcknowledgedAtSequence: link.ackAt,
			KeyID: link.keyID, CreatedAt: link.createdAt,
		}
		return nil
	})
	if err != nil {
		return ChainLinkRecord{}, err
	}
	annotateAdminAudit(ctx, req, out)
	return out, nil
}

// reanchorEvent is the config.changed event of a re-anchor, marked with the
// detection-weakening change chain_reanchored: the audit observer raises
// platform.control_disabled from it in the same transaction. It carries
// codes only, never the reason text.
func reanchorEvent(req ReanchorRequest, link chainLink) securityaudit.SecurityEvent {
	reasons := []string{
		"stream:" + link.stream,
		"break:" + strconv.FormatInt(link.breakAt, 10),
		"acknowledged:" + strconv.FormatInt(link.ackAt, 10),
		"link:" + strconv.FormatInt(link.id, 10),
		"key:" + link.keyID,
		"reason_stated",
	}
	kept := reasons[:0]
	for _, r := range reasons {
		if securityaudit.IsReasonCode(r) {
			kept = append(kept, r)
		}
	}
	e := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionChainReanchored,
		Effect:       securityaudit.EffectAllow,
		Reasons:      kept,
		PrincipalRef: userref.Ref(req.ActorUserID),
		ResourceType: chainResourceType,
		ResourceID:   link.stream + ":" + link.partition,
	}
	securityaudit.MarkControlDisabled(&e, securitysignal.ChangeChainReanchored)
	return e
}

func (s *ReanchorService) appender() (auditAppender, error) {
	if s.Appender != nil {
		return s.Appender, nil
	}
	a, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, fmt.Errorf("the audit appender: %w", err)
	}
	return a, nil
}

// annotateAdminAudit gives the request's one admin audit row (written by
// the audit middleware) the meaning of a committed re-anchor and the stated
// reason, in the row's reason field. The service records no row of its own,
// so a re-anchor has exactly one; outside an audited request it is a no-op.
func annotateAdminAudit(ctx context.Context, req ReanchorRequest, link ChainLinkRecord) {
	audit.Annotate(ctx, audit.Annotation{
		Action: fmt.Sprintf("re-anchored export chain %s partition %s at sequence %d after the break at %d",
			link.Stream, link.Partition, link.AcknowledgedAtSequence, link.BreakSequence),
		EntityType: chainResourceType,
		EntityID:   audit.ID(link.ID),
		EntityName: link.Stream + ":" + link.Partition,
		Reason:     strings.TrimSpace(req.Reason),
	})
}

// ChainBreak is one row of the chain state, as the route answers it:
// a break (open or acknowledged) or an unverifiable position.
type ChainBreak struct {
	Stream              string
	Partition           string
	Status              string
	SinceEpoch          int64
	BrokenSinceSequence int64
	DetectedAt          time.Time
	Reason              string
	// AcknowledgedAtEpoch, AcknowledgedAtSequence and LinkID are set once
	// the break was re-anchored.
	AcknowledgedAtEpoch    *int64
	AcknowledgedAtSequence *int64
	LinkID                 *int64
}

// maxChainStateRows bounds one chain state read.
const maxChainStateRows = 500

const listChainStateSQL = `
SELECT stream, partition_key, status, since_epoch, broken_since_sequence, detected_at, coalesce(reason, ''),
       acknowledged_at_epoch, acknowledged_at_sequence, link_id
  FROM elitea_runtime.audit_export_chain_state
 ORDER BY (status = 'broken' AND acknowledged_at_sequence IS NULL) DESC, detected_at DESC, stream, partition_key
 LIMIT $1`

// ChainState reads the open and acknowledged breaks (and unverifiable
// positions), at most maxChainStateRows: every open break first (the ones
// an administrator can re-anchor, so the cap never hides one behind newer
// acknowledged or unverifiable rows), then the rest, newest first.
func (s *ReanchorService) ChainState(ctx context.Context) ([]ChainBreak, error) {
	if s == nil || s.DB == nil {
		return nil, ErrReanchorIncomplete
	}
	var out []ChainBreak
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, listChainStateSQL, maxChainStateRows)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ChainBreak, error) {
			var b ChainBreak
			err := row.Scan(&b.Stream, &b.Partition, &b.Status, &b.SinceEpoch, &b.BrokenSinceSequence, &b.DetectedAt,
				&b.Reason, &b.AcknowledgedAtEpoch, &b.AcknowledgedAtSequence, &b.LinkID)
			return b, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the chain state: %w", err)
	}
	return out, nil
}
