package securitysignal

// Verification across epochs (E0.7b, issue 2332): the link at an epoch's
// start, the previous epoch against it, a closed epoch against the next
// epoch's link, and the walk over every stored epoch of a partition. See
// verify.go for what a passing verification proves.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
)

// lastRowSQL reads the stored row of an epoch with the highest
// partition_seq, and whether it is older than $3 seconds (PruneFloor) by the
// database clock, which stamped it.
const lastRowSQL = `
SELECT partition_seq, hash, recorded_at < clock_timestamp() - make_interval(secs => $3)
  FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2
 ORDER BY partition_seq DESC
 LIMIT 1`

// belowSQL reads the newest stored row of the nearest stored epoch below
// $2: its epoch, position and type, and whether a legal hold covers or
// covered that epoch (shared 0308).
const belowSQL = `
SELECT b.epoch, b.partition_seq, b.signal_type,
       elitea_runtime.security_signal_epoch_held($1, b.epoch, true)
  FROM (SELECT epoch, partition_seq, signal_type FROM elitea_runtime.security_signals
         WHERE partition = $1 AND epoch < $2
         ORDER BY epoch DESC, partition_seq DESC
         LIMIT 1) AS b`

// firstRowSQL reads the first row of an epoch.
const firstRowSQL = `
SELECT signal_type, canonical FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND partition_seq = 1`

// oldestEpochSQL reads the oldest stored epoch of a partition.
const oldestEpochSQL = `
SELECT epoch FROM elitea_runtime.security_signals
 WHERE partition = $1
 ORDER BY epoch, partition_seq
 LIMIT 1`

// epochAfterSQL reports a stored row in an epoch above $2.
const epochAfterSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signals WHERE partition = $1 AND epoch > $2)`

// prevEpochState reads what is stored of epoch prev of partition.
func prevEpochState(ctx context.Context, db DB, partition string, prev int64) (PrevEpochState, error) {
	var state PrevEpochState
	err := db.QueryRow(ctx, lastRowSQL, partition, prev, PruneFloor.Seconds()).Scan(&state.LastSeq, &state.LastHash, &state.PastFloor)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return state, fmt.Errorf("read security signals: %w", err)
	default:
		state.Stored = true
	}
	var (
		belowEpoch, belowSeq int64
		belowType            string
		belowHeld            bool
	)
	err = db.QueryRow(ctx, belowSQL, partition, prev).Scan(&belowEpoch, &belowSeq, &belowType, &belowHeld)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		state.Oldest = true
	case err != nil:
		return state, fmt.Errorf("read security signals: %w", err)
	default:
		state.KeptLinkBelow = belowSeq == 1 && belowType == EpochLinkType
		state.HeldBelow = belowHeld
	}
	return state, nil
}

// linkCutoverSQL reads the first epoch of a partition that must start with
// a link (shared 0306); no row means epoch 2.
const linkCutoverSQL = `
SELECT first_linked_epoch FROM elitea_runtime.security_signal_link_cutover WHERE partition = $1`

// firstLinkedEpoch is the first epoch of partition that must start with a
// link.
func firstLinkedEpoch(ctx context.Context, db DB, partition string) (int64, error) {
	first := int64(2)
	err := db.QueryRow(ctx, linkCutoverSQL, partition).Scan(&first)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("read the security signal link cutover: %w", err)
	}
	return first, nil
}

// firstRow reads the type and chained form of an epoch's first row.
func firstRow(ctx context.Context, db DB, partition string, epoch int64) (string, []byte, bool, error) {
	var (
		signalType string
		canonical  []byte
	)
	err := db.QueryRow(ctx, firstRowSQL, partition, epoch).Scan(&signalType, &canonical)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, fmt.Errorf("read security signals: %w", err)
	}
	return signalType, canonical, true, nil
}

// checkStart decides how the epoch of report is anchored, once its first
// row has verified in the chain. It returns the break, if any.
func checkStart(ctx context.Context, db DB, report *Report, row *storedRow, keys LinkKeySource) (*Break, error) {
	brk := func(reason string) *Break {
		return &Break{Partition: report.Partition, Epoch: report.Epoch, PartitionSeq: 1, ID: row.id, Reason: reason}
	}
	isLink := row.signalType == EpochLinkType
	if report.Epoch == 1 {
		if isLink {
			return brk("epoch 1 holds an epoch link"), nil
		}
		report.Start = StartGenesis
		// A partition that follows a closed one starts at its closure's hash.
		anchor, join, err := joinAnchor(ctx, db, report.Partition)
		if err != nil {
			return nil, err
		}
		if join != nil {
			return &Break{Partition: join.Partition, Epoch: join.Epoch, PartitionSeq: join.PartitionSeq, ID: row.id, Reason: join.Reason}, nil
		}
		if anchor != nil {
			if row.prevHash != nil && !bytes.Equal(row.prevHash, anchor[:]) {
				return brk("the first row does not continue the closed partition"), nil
			}
			report.Start = StartJoined
		}
		return nil, nil
	}
	if !isLink {
		// An epoch from before epoch links: accepted only below the
		// partition's first linked epoch (shared 0306), while the epoch
		// before it is not linked and no epoch is missing below it.
		first, err := firstLinkedEpoch(ctx, db, report.Partition)
		if err != nil {
			return nil, err
		}
		if report.Epoch >= first {
			return brk(fmt.Sprintf("the epoch does not start with an epoch link (links begin at epoch %d)", first)), nil
		}
		prevType, _, found, err := firstRow(ctx, db, report.Partition, report.Epoch-1)
		if err != nil {
			return nil, err
		}
		if found && prevType == EpochLinkType {
			return brk("the epoch does not start with an epoch link, but the epoch before it does"), nil
		}
		if !found {
			state, err := prevEpochState(ctx, db, report.Partition, report.Epoch-1)
			if err != nil {
				return nil, err
			}
			if state.Stored || !state.Oldest {
				return brk(fmt.Sprintf("epoch %d is missing while an earlier epoch is stored", report.Epoch-1)), nil
			}
		}
		report.Start = StartLegacy
		return nil, nil
	}
	verdict := CheckLink(row.canonical, report.Partition, report.Epoch, keys)
	if verdict.Reason != "" {
		return brk(verdict.Reason), nil
	}
	report.Start = verdict.Status
	state, err := prevEpochState(ctx, db, report.Partition, report.Epoch-1)
	if err != nil {
		return nil, err
	}
	pruned, err := CompareLink(verdict.Link, verdict.PrevHash, state)
	if err != nil {
		return brk(err.Error()), nil
	}
	report.PrevPruned = pruned
	return nil, nil
}

// checkAgainstNextLink checks a closed epoch, walked to its last stored row
// (last, at partition_seq reached), against the link that opens the next
// epoch, and answers the break. A next epoch with no link, or with a link
// that does not verify, is that epoch's own break or legacy start, reported
// when it is verified.
func checkAgainstNextLink(ctx context.Context, db DB, report *Report, reached int64, last []byte, keys LinkKeySource) (*Break, error) {
	signalType, canonical, found, err := firstRow(ctx, db, report.Partition, report.Epoch+1)
	if err != nil || !found || signalType != EpochLinkType {
		return nil, err
	}
	verdict := CheckLink(canonical, report.Partition, report.Epoch+1, keys)
	if verdict.Reason != "" {
		return nil, nil
	}
	report.Length, report.LinkedLength = verdict.Link.PrevLength, true
	state, err := prevEpochState(ctx, db, report.Partition, report.Epoch)
	if err != nil {
		return nil, err
	}
	// The walk, not the newest stored row, is what verified: a row past a
	// gap was already a break.
	state.Stored, state.LastSeq, state.LastHash = reached > 0, reached, last
	pruned, err := CompareLink(verdict.Link, verdict.PrevHash, state)
	if err != nil {
		seq := reached
		switch {
		case reached < report.Length:
			seq = reached + 1
		case reached > report.Length:
			seq = report.Length + 1
		}
		return &Break{Partition: report.Partition, Epoch: report.Epoch, PartitionSeq: seq, Reason: err.Error()}, nil
	}
	report.Pruned = pruned
	return nil, nil
}

// agreesLink checks the queryable columns of a link row against its form.
func (r *storedRow) agreesLink() error {
	d, ok := decodeLinkForm(r.canonical)
	if !ok {
		return errors.New("the epoch link form does not decode")
	}
	c := d.LinkCanonical
	occurred, err := time.Parse(time.RFC3339Nano, c.Time)
	switch {
	case err != nil:
		return errors.New("the epoch link form has no valid time")
	case r.partitionSeq != 1:
		return errors.New("an epoch link inside an epoch")
	case c.Partition != r.partition || c.Epoch != r.epoch || c.PartitionSeq != r.partitionSeq:
		return errors.New("the chain position does not match the chained form")
	case c.EventID != r.eventID:
		return errors.New("event_id does not match the chained form")
	}
	if err := r.agreesProject(c.Form, c.Partition, c.ProjectGUID, d.ProjectNumber); err != nil {
		return err
	}
	switch {
	case r.signalType != EpochLinkType || r.category != epochLinkCategory || r.severity != string(SeverityInfo):
		return errors.New("the epoch link columns do not match the chained form")
	case !occurred.Equal(r.occurredAt):
		return errors.New("occurred_at does not match the chained form")
	case r.conversationID != nil || r.executionID != nil:
		return errors.New("an epoch link has no correlation")
	case r.hold != HoldKeys{}:
		return errors.New("an epoch link names no person and no agent")
	}
	return nil
}

// PartitionReport is the result of verifying every stored epoch of a
// partition, oldest first.
type PartitionReport struct {
	Partition string
	Epochs    []Report
	// Break is the first break of any epoch; the walk stops there.
	Break *Break
	// Acknowledged lists the breaks a signed re-anchor acknowledged
	// (ADR-0058 E4.15b), oldest first; the walk resumed after each.
	Acknowledged []chainlink.Acknowledgement
}

// Verified reports a partition whose every epoch verified (Report.Verified).
func (p PartitionReport) Verified() bool {
	if p.Break != nil {
		return false
	}
	for _, r := range p.Epochs {
		if !r.Verified() {
			return false
		}
	}
	return true
}

// VerifyPartition verifies every stored epoch of partition, from the oldest
// stored one to the head's, with VerifyEpoch, and stops at the first break.
// Run it in one REPEATABLE READ transaction.
func VerifyPartition(ctx context.Context, db DB, partition string, keys LinkKeySource) (PartitionReport, error) {
	out := PartitionReport{Partition: partition}
	if db == nil {
		return out, errors.New("security signal verify needs a database")
	}
	if !partitionPattern.MatchString(partition) {
		return out, errors.New("security signal verify needs a partition")
	}
	var (
		headEpoch, headSeq int64
		headHash           []byte
	)
	err := db.QueryRow(ctx, verifyHeadSQL, partition).Scan(&headEpoch, &headSeq, &headHash)
	if errors.Is(err, pgx.ErrNoRows) {
		// VerifyEpoch reports rows stored without a head.
		r, err := VerifyEpoch(ctx, db, partition, 1, keys)
		out.Epochs, out.Break = []Report{r}, r.Break
		return out, err
	}
	if err != nil {
		return out, fmt.Errorf("read the security signal head: %w", err)
	}
	var after bool
	if err := db.QueryRow(ctx, epochAfterSQL, partition, headEpoch).Scan(&after); err != nil {
		return out, fmt.Errorf("read security signals: %w", err)
	}
	if after {
		out.Break = &Break{Partition: partition, Epoch: headEpoch + 1, PartitionSeq: 1, Reason: "rows in an epoch after the head's"}
		return out, nil
	}
	oldest := headEpoch
	if err := db.QueryRow(ctx, oldestEpochSQL, partition).Scan(&oldest); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("read security signals: %w", err)
	}
	links := ledgerLinks(partition, keys)
	var resumeAt int64
	for epoch := oldest; epoch <= headEpoch; epoch++ {
		r, err := verifyEpochFrom(ctx, db, partition, epoch, keys, links, resumeAt)
		if err != nil {
			return out, err
		}
		out.Epochs = append(out.Epochs, r)
		out.Acknowledged = append(out.Acknowledged, r.Acknowledged...)
		if r.Break != nil {
			out.Break = r.Break
			return out, nil
		}
		resumeAt = 0
		if r.ResumeAt != nil {
			// A re-anchor acknowledged a position in a later epoch: the
			// epochs before it are inside the acknowledged range.
			epoch, resumeAt = r.ResumeAt.Epoch-1, r.ResumeAt.Sequence
		}
	}
	return out, nil
}

// EpochStartVerdict is how one epoch of a partition is anchored, as
// CheckEpochStart finds it.
type EpochStartVerdict struct {
	// Start is how the epoch is anchored; empty when it has no first row.
	Start EpochStart
	// PrevPruned names a previous epoch retention deleted, whole or in part.
	PrevPruned string
	// Break is set when the anchor itself breaks the chain: a link that does
	// not verify, a previous epoch that does not match it (even when the link
	// is unsigned), or a missing epoch no prune or hold explains.
	Break *Break
	// FirstHash and FirstPrevHash are the first row's chain links.
	FirstHash, FirstPrevHash []byte
}

// Verified reports an anchor that is trusted: no break, a stored first row,
// a link that is signed and checked (or a genesis or legacy start), and no
// pruned previous epoch the link could not be compared with.
func (v EpochStartVerdict) Verified() bool {
	return v.Break == nil && v.Start != "" && v.Start != LinkUnsigned && v.Start != LinkUnverified && v.PrevPruned == PrunedNone
}

const epochStartRowSQL = `
SELECT id, signal_type, canonical, prev_hash, hash FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND partition_seq = 1`

// CheckEpochStart checks the first row of (partition, epoch) the way the
// verifier does (checkStart): the epoch link's signature with keys (nil:
// none held) and the previous epoch against the link, or a legacy or genesis
// start. It does not walk the epoch. The audit export relay (E4.8a) runs it
// once per epoch it exports. A missing first row is a break.
func CheckEpochStart(ctx context.Context, db DB, partition string, epoch int64, keys LinkKeySource) (EpochStartVerdict, error) {
	var (
		row     storedRow
		verdict EpochStartVerdict
	)
	err := db.QueryRow(ctx, epochStartRowSQL, partition, epoch).Scan(&row.id, &row.signalType, &row.canonical, &verdict.FirstPrevHash, &verdict.FirstHash)
	row.prevHash = verdict.FirstPrevHash
	if errors.Is(err, pgx.ErrNoRows) {
		verdict.Break = &Break{Partition: partition, Epoch: epoch, PartitionSeq: 1, Reason: "the first row of the epoch is missing"}
		return verdict, nil
	}
	if err != nil {
		return verdict, fmt.Errorf("read security signals: %w", err)
	}
	report := Report{Partition: partition, Epoch: epoch}
	brk, err := checkStart(ctx, db, &report, &row, keys)
	if err != nil {
		return verdict, err
	}
	verdict.Start, verdict.PrevPruned, verdict.Break = report.Start, report.PrevPruned, brk
	return verdict, nil
}
