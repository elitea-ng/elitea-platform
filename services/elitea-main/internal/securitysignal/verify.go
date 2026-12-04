package securitysignal

// The verifier of the ledger chain (ADR-0058 decision 4, "What the chain
// proves, and against whom").
//
// It recomputes one (partition, epoch) chain from its first row with
// securityaudit.ChainVerifier and names the first row that does not verify.
// It also checks that the queryable columns of each row agree with its
// chained form, so a column changed behind the append-only trigger is found
// too.
//
// What a passing verification proves: no row of the epoch was changed,
// removed or inserted by anything that does not hold the ledger's write path
// and cannot rewrite the whole epoch consistently. It does NOT by itself
// detect a holder of the database credential who rewrites the rows and the
// hashes of an open epoch together (by default Main, the scheduler and the
// gateway share one DSN). What catches that is the signed checkpoint an
// external sink already received (ADR-0058 E4.8): its signing key is not in
// the database and the receiver holds the earlier head.
//
// Epochs: each epoch is its own chain from partition_seq 1, whose first row
// has the zero prev_hash. The first row of every epoch after the first is
// the signed epoch link (E0.7b, epoch_link.go) that records the previous
// epoch's head hash and length. VerifyEpoch checks the link's signature and,
// when the previous epoch is stored, that its last row and length agree with
// the link; for a closed epoch it also checks itself against the link of the
// next epoch. Retention deletes a partition's oldest unpinned epoch first,
// newest rows first, and keeps every epoch a legal hold pins (E0.7c), so a
// previous epoch that is gone (also between two stored epochs, around a
// held one), or an epoch cut short at its newest end with rows older than
// PruneFloor, is a prune and is named (Report.PrevPruned, Report.Pruned),
// never a break; a forged link or a missing link is a break. The epoch
// after a held one keeps its link while the held epoch is stored, so the
// held epoch's end is still checked against it.
// VerifyPartition walks every stored epoch of a partition.
//
// Epochs written before E0.7b start with an ordinary signal row (the zero
// prev_hash and no link). They verify with Start StartLegacy, but only
// below the partition's first linked epoch, which shared 0306 recorded at
// the upgrade (no row: epoch 2), and never after a linked epoch. Rewriting a linked epoch into that older
// form is still caught, because the link of the next epoch records its head
// hash and length, back to the open epoch, which the append-only trigger
// keeps.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// verifyPage is the number of rows one read returns.
const verifyPage = 1000

// Break names the first row of an epoch that does not verify.
type Break struct {
	Partition    string
	Epoch        int64
	PartitionSeq int64
	// ID is the row id, 0 when the row is missing.
	ID     int64
	Reason string
}

func (b *Break) Error() string {
	return fmt.Sprintf("security signal chain broken at partition %s epoch %d partition_seq %d: %s",
		b.Partition, b.Epoch, b.PartitionSeq, b.Reason)
}

// EpochStart is how an epoch's chain is anchored.
type EpochStart string

const (
	// StartGenesis: epoch 1, which has no link.
	StartGenesis EpochStart = "genesis"
	// LinkSigned: the epoch starts with a link whose signature verifies.
	LinkSigned EpochStart = "signed"
	// LinkUnsigned: the link was written while the signing key was missing.
	// The chain holds, but the epoch is never reported as verified.
	LinkUnsigned EpochStart = "unsigned"
	// LinkUnverified: the link is signed, but the verifier holds no public
	// key of the signing key, so the signature was not checked.
	LinkUnverified EpochStart = "unverified"
	// StartLegacy: an epoch written before epoch links existed; accepted
	// only below the partition's first linked epoch (shared 0306).
	StartLegacy EpochStart = "legacy"
)

// Report is the result of verifying one epoch.
type Report struct {
	Partition string
	Epoch     int64
	// Checked counts the rows that verified.
	Checked int64
	// Current is true when the epoch is the partition's current one; Length
	// is then the head's last_seq, which the walk must reach. For a closed
	// epoch Length is the length the next epoch's link records (LinkedLength
	// true), or 0 when the next epoch has no link (StartLegacy).
	Current      bool
	Length       int64
	LinkedLength bool
	// Start is how the epoch is anchored; empty when it has no stored row.
	Start EpochStart
	// PrevPruned names a previous epoch that retention deleted (PrunedWhole)
	// or is deleting (PrunedPartial), as the link of this epoch shows.
	PrevPruned string
	// Pruned is PrunedPartial (or PrunedWhole) when this closed epoch was
	// cut short at its newest end by a sweep in progress, as the next
	// epoch's link shows.
	Pruned string
	// Break is the first place the chain does not verify; nil when it holds.
	Break *Break
}

// Verified reports an epoch whose chain holds and whose anchor is trusted:
// no break, and Start is not LinkUnsigned or LinkUnverified.
func (r Report) Verified() bool {
	return r.Break == nil && r.Start != LinkUnsigned && r.Start != LinkUnverified
}

// DB is what the verifier reads through. Run it in one REPEATABLE READ
// transaction, so every page and the head come from one snapshot.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const verifyHeadSQL = `
SELECT epoch, last_seq, last_hash FROM elitea_runtime.security_signal_heads WHERE partition = $1`

const verifyAnyRowSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signals WHERE partition = $1)`

const verifyEpochRowSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signals WHERE partition = $1 AND epoch = $2)`

// partitionPattern is the stored partition form (shared migration 0294).
var partitionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})$`)

const verifyPageSQL = `
SELECT id, partition, epoch, partition_seq, event_id::text, project_id, signal_type, category,
       severity, occurred_at, conversation_id::text, execution_id, canonical, prev_hash, hash,
       coalesce(actor_surrogate::text, ''), coalesce(target_surrogate::text, ''),
       coalesce(author_surrogate::text, ''), coalesce(agent_id, 0), coalesce(actor_agent_id, 0)
  FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND partition_seq >= $3
 ORDER BY partition_seq
 LIMIT $4`

// storedRow is one row as the verifier reads it.
type storedRow struct {
	id             int64
	partition      string
	epoch          int64
	partitionSeq   int64
	eventID        string
	projectID      int64
	signalType     string
	category       string
	severity       string
	occurredAt     time.Time
	conversationID *string
	executionID    *string
	canonical      []byte
	prevHash       []byte
	hash           []byte
	// hold is the row's legal hold columns (hold.go, shared 0308).
	hold HoldKeys
}

// VerifyEpoch verifies one (partition, epoch) from its first row: the chain,
// its link (whose signature keys verifies; nil keys reports a signed link as
// LinkUnverified) against the previous epoch, and for a closed epoch itself
// against the next epoch's link.
func VerifyEpoch(ctx context.Context, db DB, partition string, epoch int64, keys LinkKeySource) (Report, error) {
	if db == nil {
		return Report{}, errors.New("security signal verify needs a database")
	}
	if !partitionPattern.MatchString(partition) || epoch < 1 {
		return Report{}, errors.New("security signal verify needs a partition and an epoch of 1 or more")
	}
	report := Report{Partition: partition, Epoch: epoch}

	var (
		headEpoch, headSeq int64
		headHash           []byte
	)
	err := db.QueryRow(ctx, verifyHeadSQL, partition).Scan(&headEpoch, &headSeq, &headHash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// No head: nothing may have been appended to the partition. Rows
		// without a head mean the head was removed.
		var stored bool
		if err := db.QueryRow(ctx, verifyAnyRowSQL, partition).Scan(&stored); err != nil {
			return report, fmt.Errorf("read security signals: %w", err)
		}
		if stored {
			report.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: 1, Reason: "the partition head is missing"}
			return report, nil
		}
	case err != nil:
		return report, fmt.Errorf("read the security signal head: %w", err)
	case headEpoch == epoch:
		report.Current, report.Length = true, headSeq
	case epoch > headEpoch:
		// An epoch after the head's: no row may exist there.
		var stored bool
		if err := db.QueryRow(ctx, verifyEpochRowSQL, partition, epoch).Scan(&stored); err != nil {
			return report, fmt.Errorf("read security signals: %w", err)
		}
		if stored {
			report.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: 1, Reason: "rows in an epoch after the head's"}
			return report, nil
		}
	}

	var current *storedRow
	verifier := securityaudit.NewChainVerifierWith(partition, 1, securityaudit.ZeroHash,
		func(securityaudit.StoredRow) ([]byte, error) {
			if err := current.agrees(); err != nil {
				return nil, err
			}
			return current.canonical, nil
		})
	var (
		last  []byte
		start *storedRow
	)
	next := int64(1)
	for {
		rows, err := db.Query(ctx, verifyPageSQL, partition, epoch, next, verifyPage)
		if err != nil {
			return report, fmt.Errorf("read security signals: %w", err)
		}
		n := 0
		for rows.Next() {
			var row storedRow
			if err := rows.Scan(&row.id, &row.partition, &row.epoch, &row.partitionSeq, &row.eventID,
				&row.projectID, &row.signalType, &row.category, &row.severity, &row.occurredAt,
				&row.conversationID, &row.executionID, &row.canonical, &row.prevHash, &row.hash,
				&row.hold.ActorSurrogate, &row.hold.TargetSurrogate, &row.hold.AuthorSurrogate,
				&row.hold.AgentID, &row.hold.ActorAgentID); err != nil {
				rows.Close()
				return report, fmt.Errorf("scan security signals: %w", err)
			}
			n++
			current = &row
			if broken := verifier.Check(securityaudit.StoredRow{
				Seq: row.id, PartitionKey: row.partition, PartitionSeq: row.partitionSeq,
				EventID: row.eventID, Event: row.canonical, PrevHash: row.prevHash, Hash: row.hash,
			}); broken != nil {
				rows.Close()
				report.Checked = verifier.Checked()
				report.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: broken.PartitionSeq, Reason: broken.Reason}
				if broken.PartitionSeq == row.partitionSeq {
					report.Break.ID = row.id
				}
				return report, nil
			}
			if row.partitionSeq == 1 {
				// Checked once the page is read: the connection serves
				// one query at a time.
				first := row
				start = &first
			}
			last = row.hash
			next = row.partitionSeq + 1
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return report, fmt.Errorf("read security signals: %w", err)
		}
		if start != nil {
			brk, err := checkStart(ctx, db, &report, start, keys)
			if err != nil {
				return report, err
			}
			if brk != nil {
				report.Checked = verifier.Checked()
				report.Break = brk
				return report, nil
			}
			start = nil
		}
		if n < verifyPage {
			break
		}
	}
	report.Checked = verifier.Checked()
	if !report.Current && headEpoch > epoch {
		if err := checkAgainstNextLink(ctx, db, &report, last, keys); err != nil {
			return report, err
		}
		if report.Break != nil {
			return report, nil
		}
	}
	if report.Current {
		switch {
		case report.Checked < report.Length:
			// The newest rows are gone: the head remembers them.
			report.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: report.Checked + 1,
				Reason: fmt.Sprintf("row missing: the head is at partition_seq %d", report.Length)}
		case report.Checked > report.Length:
			report.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: report.Length + 1,
				Reason: "row beyond the head"}
		case report.Length > 0 && !bytes.Equal(last, headHash):
			report.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: report.Length,
				Reason: "the head hash does not match the last row"}
		}
	}
	return report, nil
}

// agrees checks the queryable columns against the chained form. A link row
// is only valid in the link form, and the reserved link type only there.
func (r *storedRow) agrees() error {
	var form struct {
		Form string `json:"form"`
	}
	if err := json.Unmarshal(r.canonical, &form); err != nil {
		return errors.New("the chained form does not decode")
	}
	if form.Form == EpochLinkForm {
		return r.agreesLink()
	}
	if r.signalType == EpochLinkType {
		return errors.New("the reserved epoch link type outside the link form")
	}
	var c Canonical
	if err := json.Unmarshal(r.canonical, &c); err != nil {
		return errors.New("the chained form does not decode")
	}
	if c.Form != CanonicalForm {
		return fmt.Errorf("unknown chained form %q", c.Form)
	}
	occurred, err := time.Parse(time.RFC3339Nano, c.Time)
	if err != nil {
		return errors.New("the chained form has no valid time")
	}
	var conversation, execution string
	if c.Correlation != nil {
		conversation, execution = c.Correlation.ConversationID, c.Correlation.CorrelationID
	}
	switch {
	case c.Partition != r.partition || c.Epoch != r.epoch || c.PartitionSeq != r.partitionSeq:
		return errors.New("the chain position does not match the chained form")
	case c.EventID != r.eventID:
		return errors.New("event_id does not match the chained form")
	case c.ProjectID != r.projectID:
		return errors.New("project_id does not match the chained form")
	case c.Signal.Type != r.signalType || c.Signal.Category != r.category:
		return errors.New("the signal type does not match the chained form")
	case string(c.Signal.Severity) != r.severity:
		return errors.New("severity does not match the chained form")
	case !occurred.Equal(r.occurredAt):
		return errors.New("occurred_at does not match the chained form")
	case conversation != deref(r.conversationID):
		return errors.New("conversation_id does not match the chained form")
	case execution != deref(r.executionID):
		return errors.New("execution_id does not match the chained form")
	case r.hold != holdKeysOf(c.Actor, c.Target, c.Signal.Provenance):
		// A row whose hold columns differ from its form could escape a
		// legal hold (shared 0308).
		return errors.New("the legal hold columns do not match the chained form")
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
