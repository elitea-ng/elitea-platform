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
// Epochs: each epoch is its own chain from partition_seq 1. Until the signed
// epoch link (E0.7b) exists, the first row of every epoch has a zero
// prev_hash; E0.7b anchors it to the previous epoch's head.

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

// Report is the result of verifying one epoch.
type Report struct {
	Partition string
	Epoch     int64
	// Checked counts the rows that verified.
	Checked int64
	// Current is true when the epoch is the partition's current one; Length
	// is then the head's last_seq, which the walk must reach. For an earlier
	// (closed) epoch the length is not stored here: rows removed from the
	// end of a closed epoch are found by the signed epoch link of E0.7b,
	// which records the length and head hash of the epoch it closes. Until
	// then Report.Current false means "verified up to the last stored row".
	Current bool
	Length  int64
	// Break is the first place the chain does not verify; nil when it holds.
	Break *Break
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
       severity, occurred_at, conversation_id::text, execution_id, canonical, prev_hash, hash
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
}

// VerifyEpoch verifies one (partition, epoch) from its first row.
func VerifyEpoch(ctx context.Context, db DB, partition string, epoch int64) (Report, error) {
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
	var last []byte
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
				&row.conversationID, &row.executionID, &row.canonical, &row.prevHash, &row.hash); err != nil {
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
			last = row.hash
			next = row.partitionSeq + 1
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return report, fmt.Errorf("read security signals: %w", err)
		}
		if n < verifyPage {
			break
		}
	}
	report.Checked = verifier.Checked()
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

// agrees checks the queryable columns against the chained form.
func (r *storedRow) agrees() error {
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
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
