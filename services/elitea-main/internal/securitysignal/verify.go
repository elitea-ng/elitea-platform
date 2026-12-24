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
// newest rows first, keeps every epoch a legal hold pins (E0.7c) and the
// link of the epoch after it. The states that leaves (CompareLink) are
// prunes and are named (Report.PrevPruned, Report.Pruned), never a break;
// an epoch missing between two epochs that hold signals, a cut no sweep or
// hold explains, a forged link or a missing link is a break. The kept link
// still checks the held epoch's end.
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
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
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
	// StartJoined: epoch 1 of a partition that follows a partition the switch
	// to GUIDs closed: its first row is chained over the last row of the old
	// partition, whose closure record and head agree (joinAnchor).
	StartJoined EpochStart = "joined"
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
	// Acknowledged lists the breaks of the epoch a signed re-anchor
	// acknowledged (ADR-0058 E4.15b): the walk resumed after each one's
	// acknowledged row; the rows from the break to it are not checked.
	Acknowledged []chainlink.Acknowledgement
	// ResumeAt is set when the last acknowledged position is in a later
	// epoch: the rest of this epoch was not checked, and VerifyPartition
	// resumes there.
	ResumeAt *chainlink.Position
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

// partitionPattern is the stored partition form: a project number of a chain
// the switch closed (shared migration 0294), or a GUID (shared migration 0433).
var partitionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// numberPartitionPattern is a partition of the chain before the switch.
var numberPartitionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,18})$`)

const verifyPageSQL = `
SELECT id, partition, epoch, partition_seq, event_id::text, project_id, project_guid, signal_type, category,
       severity, occurred_at, conversation_id::text, execution_id, canonical, prev_hash, hash,
       coalesce(actor_surrogate::text, ''), coalesce(target_surrogate::text, ''),
       coalesce(author_surrogate::text, ''), coalesce(agent_guid, '00000000-0000-0000-0000-000000000000'::uuid),
       coalesce(actor_agent_guid, '00000000-0000-0000-0000-000000000000'::uuid),
       coalesce(agent_id, 0), coalesce(actor_agent_id, 0)
  FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND partition_seq >= $3
 ORDER BY partition_seq
 LIMIT $4`

// storedRow is one row as the verifier reads it.
type storedRow struct {
	id           int64
	partition    string
	epoch        int64
	partitionSeq int64
	eventID      string
	// projectNumber is the project of a row chained before the switch,
	// projectGUID the project of a row after it; one of the two is set.
	projectNumber  *int64
	projectGUID    *objectids.ProjectID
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
//
// A break that a chain re-anchor acknowledges (ADR-0058 E4.15b, package
// chainlink: a link of the security_signal stream signed with a key of
// keys, the same signing key) is listed in Report.Acknowledged, and the walk
// resumes after the acknowledged row. When the acknowledged position is in
// a later epoch the rest of this one is not checked (Report.ResumeAt).
func VerifyEpoch(ctx context.Context, db DB, partition string, epoch int64, keys LinkKeySource) (Report, error) {
	return verifyEpochFrom(ctx, db, partition, epoch, keys, ledgerLinks(partition, keys), 0)
}

// ledgerLinks is the re-anchor resolver of one ledger partition's walk.
func ledgerLinks(partition string, keys LinkKeySource) *chainlink.Resolver {
	r := &chainlink.Resolver{Stream: chainlink.StreamSecuritySignals, Partition: partition}
	if keys != nil {
		r.Keys = keys
	}
	return r
}

// verifyEpoch is VerifyEpoch from the row after partition_seq after (0: from
// the first row), anchored on that row's stored hash: the acknowledged row
// of a re-anchor in an earlier epoch.
func verifyEpochFrom(ctx context.Context, db DB, partition string, epoch int64, keys LinkKeySource, links *chainlink.Resolver, after int64) (Report, error) {
	if db == nil {
		return Report{}, errors.New("security signal verify needs a database")
	}
	if !partitionPattern.MatchString(partition) || epoch < 1 {
		return Report{}, errors.New("security signal verify needs a partition and an epoch of 1 or more")
	}
	report := Report{Partition: partition, Epoch: epoch}
	if numberPartitionPattern.MatchString(partition) {
		brk, err := checkClosed(ctx, db, partition)
		if err != nil || brk != nil {
			report.Break = brk
			return report, err
		}
	}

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

	w := &epochWalk{db: db, keys: keys, links: links, report: &report}
	if after == 0 {
		// A re-anchor of a break in an earlier epoch that acknowledges a
		// position in this one: the walk starts after it.
		d, err := links.Entering(ctx, db, epoch)
		if err != nil {
			return report, err
		}
		if d.Verdict == chainlink.Acknowledged {
			report.Acknowledged = append(report.Acknowledged, d.Acknowledgement())
			after = d.Link.Acknowledged.Sequence
		}
	}
	if after > 0 {
		missing, err := w.anchorAt(ctx, after)
		if err != nil || missing != nil {
			report.Break = missing
			return report, err
		}
	} else {
		anchor := securityaudit.ZeroHash
		if epoch == 1 {
			joined, brk, err := joinAnchor(ctx, db, partition)
			if err != nil || brk != nil {
				report.Break = brk
				return report, err
			}
			if joined != nil {
				anchor = *joined
			}
		}
		w.restart(1, anchor)
	}
	for {
		brk, observed, err := w.walk(ctx, headEpoch, headHash)
		if err != nil {
			report.Checked = w.checked + w.verifier.Checked()
			return report, err
		}
		report.Checked = w.checked + w.verifier.Checked()
		if brk == nil {
			return report, nil
		}
		resumed, err := w.resume(ctx, brk, observed)
		if err != nil {
			return report, err
		}
		if !resumed {
			report.Break = brk
			return report, nil
		}
		if report.ResumeAt != nil {
			// Acknowledged in a later epoch: the rest of this one is not
			// checked.
			report.Checked = w.checked
			return report, nil
		}
	}
}

// epochWalk is one verifyEpoch walk: the verifier of the current stretch
// (from the first row, or from the last re-anchor) and the rows checked by
// earlier stretches.
type epochWalk struct {
	db       DB
	keys     LinkKeySource
	links    *chainlink.Resolver
	report   *Report
	verifier *securityaudit.ChainVerifier
	current  *storedRow
	checked  int64
}

func (w *epochWalk) restart(from int64, anchor securityaudit.Hash) {
	if w.verifier != nil {
		w.checked += w.verifier.Checked()
	}
	w.verifier = securityaudit.NewChainVerifierWith(w.report.Partition, from, anchor,
		func(securityaudit.StoredRow) ([]byte, error) {
			if err := w.current.agrees(); err != nil {
				return nil, err
			}
			return w.current.canonical, nil
		})
}

// reachedSQL reads the stored hash of one row of the epoch.
const reachedSQL = `
SELECT hash FROM elitea_runtime.security_signals WHERE partition = $1 AND epoch = $2 AND partition_seq = $3`

// anchorAt restarts the walk after the row at seq of the epoch, anchored on
// its stored hash; a missing row is the break it answers.
func (w *epochWalk) anchorAt(ctx context.Context, seq int64) (*Break, error) {
	var hash []byte
	err := w.db.QueryRow(ctx, reachedSQL, w.report.Partition, w.report.Epoch, seq).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(hash) != len(securityaudit.Hash{})) {
		return &Break{Partition: w.report.Partition, Epoch: w.report.Epoch, PartitionSeq: seq,
			Reason: "row missing: the acknowledged row of a re-anchor is not stored"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the acknowledged row: %w", err)
	}
	var anchor securityaudit.Hash
	copy(anchor[:], hash)
	w.restart(seq+1, anchor)
	return nil, nil
}

// resume asks whether brk is acknowledged and, when it is, restarts the walk
// after the acknowledged row (in this epoch), or sets Report.ResumeAt (in a
// later one). A refused link adds its reason to brk.
func (w *epochWalk) resume(ctx context.Context, brk *Break, observed int64) (bool, error) {
	at := chainlink.Position{Epoch: w.report.Epoch, Sequence: brk.PartitionSeq}
	seen := chainlink.Position{}
	if observed > 0 {
		seen = chainlink.Position{Epoch: w.report.Epoch, Sequence: observed}
	}
	d, err := w.links.Decide(ctx, w.db, chainlink.Break{At: at, Observed: seen})
	if err != nil {
		return false, err
	}
	switch d.Verdict {
	case chainlink.Refused:
		brk.Reason += "; " + d.Reason
		return false, nil
	case chainlink.NotAcknowledged:
		return false, nil
	}
	ack := d.Link.Acknowledged
	if ack.Epoch > w.report.Epoch {
		w.report.Acknowledged = append(w.report.Acknowledged, d.Acknowledgement())
		w.report.ResumeAt = &ack
		return true, nil
	}
	missing, err := w.anchorAt(ctx, ack.Sequence)
	if err != nil {
		return false, err
	}
	if missing != nil {
		*brk = *missing
		return false, nil
	}
	w.report.Acknowledged = append(w.report.Acknowledged, d.Acknowledgement())
	return true, nil
}

// walk checks the epoch's rows from the verifier's position, then its
// start, its end against the next epoch's link and the head. It returns the
// first break and the stored row it was seen at (0: none).
func (w *epochWalk) walk(ctx context.Context, headEpoch int64, headHash []byte) (*Break, int64, error) {
	report, db := w.report, w.db
	partition, epoch := report.Partition, report.Epoch
	var start *storedRow
	next := w.verifier.Next()
	for {
		rows, err := db.Query(ctx, verifyPageSQL, partition, epoch, next, verifyPage)
		if err != nil {
			return nil, 0, fmt.Errorf("read security signals: %w", err)
		}
		n := 0
		for rows.Next() {
			var row storedRow
			if err := rows.Scan(&row.id, &row.partition, &row.epoch, &row.partitionSeq, &row.eventID,
				&row.projectNumber, &row.projectGUID, &row.signalType, &row.category, &row.severity, &row.occurredAt,
				&row.conversationID, &row.executionID, &row.canonical, &row.prevHash, &row.hash,
				&row.hold.ActorSurrogate, &row.hold.TargetSurrogate, &row.hold.AuthorSurrogate,
				&row.hold.AgentID, &row.hold.ActorAgentID,
				&row.hold.LegacyAgentID, &row.hold.LegacyActorAgentID); err != nil {
				rows.Close()
				return nil, 0, fmt.Errorf("scan security signals: %w", err)
			}
			n++
			w.current = &row
			if broken := w.verifier.Check(securityaudit.StoredRow{
				Seq: row.id, PartitionKey: row.partition, PartitionSeq: row.partitionSeq,
				EventID: row.eventID, Event: row.canonical, PrevHash: row.prevHash, Hash: row.hash,
			}); broken != nil {
				rows.Close()
				brk := &Break{Partition: partition, Epoch: epoch, PartitionSeq: broken.PartitionSeq, Reason: broken.Reason}
				if broken.PartitionSeq == row.partitionSeq {
					brk.ID = row.id
				}
				return brk, row.partitionSeq, nil
			}
			if row.partitionSeq == 1 {
				// Checked once the page is read: the connection serves
				// one query at a time.
				first := row
				start = &first
			}
			next = row.partitionSeq + 1
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, fmt.Errorf("read security signals: %w", err)
		}
		if start != nil {
			brk, err := checkStart(ctx, db, report, start, w.keys)
			if err != nil {
				return nil, 0, err
			}
			if brk != nil {
				return brk, 1, nil
			}
			start = nil
		}
		if n < verifyPage {
			break
		}
	}
	// reached is the last position the chain verified to (or resumed at),
	// last that row's hash.
	reached := w.verifier.Next() - 1
	var last []byte
	if reached > 0 {
		last = w.verifier.Prev()
	}
	if !report.Current && headEpoch > epoch {
		if brk, err := checkAgainstNextLink(ctx, db, report, reached, last, w.keys); err != nil || brk != nil {
			return brk, 0, err
		}
	}
	if report.Current {
		switch {
		case reached < report.Length:
			// The newest rows are gone: the head remembers them.
			return &Break{Partition: partition, Epoch: epoch, PartitionSeq: reached + 1,
				Reason: fmt.Sprintf("row missing: the head is at partition_seq %d", report.Length)}, 0, nil
		case reached > report.Length:
			return &Break{Partition: partition, Epoch: epoch, PartitionSeq: report.Length + 1,
				Reason: "row beyond the head"}, 0, nil
		case report.Length > 0 && !bytes.Equal(last, headHash):
			return &Break{Partition: partition, Epoch: epoch, PartitionSeq: report.Length,
				Reason: "the head hash does not match the last row"}, 0, nil
		}
	}
	return nil, 0, nil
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
	if form.Form == EpochLinkForm || form.Form == LegacyEpochLinkForm {
		return r.agreesLink()
	}
	if r.signalType == EpochLinkType {
		return errors.New("the reserved epoch link type outside the link form")
	}
	c, err := DecodeCanonical(r.canonical)
	if err != nil {
		if errors.Is(err, ErrUnknownForm) {
			return fmt.Errorf("unknown chained form %q", form.Form)
		}
		return err
	}
	occurred, err := time.Parse(time.RFC3339Nano, c.Time)
	if err != nil {
		return errors.New("the chained form has no valid time")
	}
	var conversation, execution string
	if c.Correlation != nil {
		conversation, execution = c.Correlation.ConversationID, c.Correlation.CorrelationID
	}
	if err := r.agreesProject(c.Form, c.Partition, c.ProjectGUID, c.ProjectNumber); err != nil {
		return err
	}
	switch {
	case c.Partition != r.partition || c.Epoch != r.epoch || c.PartitionSeq != r.partitionSeq:
		return errors.New("the chain position does not match the chained form")
	case c.EventID != r.eventID:
		return errors.New("event_id does not match the chained form")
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
	case r.hold != holdKeysOf(c.Actor, c.Target, c.Signal.Provenance).forForm(c.Form):
		// A row whose hold columns differ from its form could escape a
		// legal hold (shared 0308, 0433).
		return errors.New("the legal hold columns do not match the chained form")
	}
	return nil
}

// agreesProject checks the project columns against the chained form. A row of
// the form before the switch names its project by a number, sits in a
// partition that is that number, and has no GUID column; a row of the form
// after it names the GUID, sits in the partition that is the GUID, and has no
// number. The platform is the number 0 before, and the nil GUID after.
func (r *storedRow) agreesProject(form, partition, guid string, number int64) error {
	switch form {
	case LegacyCanonicalForm, LegacyEpochLinkForm:
		switch {
		case r.projectNumber == nil || r.projectGUID != nil:
			return errors.New("project_id and project_guid do not match the form of the chained form")
		case *r.projectNumber != number:
			return errors.New("project_id does not match the chained form")
		case !numberPartitionPattern.MatchString(partition):
			return errors.New("a chained form with a project number outside a partition of numbers")
		}
		return nil
	}
	switch {
	case r.projectGUID == nil || r.projectNumber != nil:
		return errors.New("project_id and project_guid do not match the form of the chained form")
	case r.projectGUID.String() != guid || guid != partition:
		return errors.New("project_guid does not match the chained form")
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// joinSQL reads the old partition that the switch closed to a partition (the
// platform partition follows "0", a project's GUID the partition of its
// number), with the closure record of that old partition.
const joinSQL = `
SELECT o.partition, o.epoch, o.last_seq, o.last_hash,
       c.last_epoch, c.last_seq, c.last_hash
  FROM elitea_runtime.security_signal_heads AS o
  LEFT JOIN elitea_runtime.security_signal_chain_closures AS c ON c.partition = o.partition
 WHERE o.closed_to = $1 AND (o.partition = '0') = ($1 = '` + PlatformPartition + `')
 ORDER BY o.partition
 LIMIT 1`

// joinAnchor is the hash that epoch 1 of a partition after the switch starts
// from. A partition that no old partition was closed to starts at the zero hash
// (nil is returned). When one was, its first row is chained over the last row of
// the old partition, which the closure record of the switch names: the closure
// must agree with the old head (a closed head does not move), and a closed
// partition with no closure record is a break, as is a closure that differs.
func joinAnchor(ctx context.Context, db DB, partition string) (*securityaudit.Hash, *Break, error) {
	if numberPartitionPattern.MatchString(partition) {
		return nil, nil, nil
	}
	var (
		old                      string
		headEpoch, headSeq       int64
		headHash                 []byte
		closureEpoch, closureSeq *int64
		closureHash              []byte
	)
	err := db.QueryRow(ctx, joinSQL, partition).Scan(&old, &headEpoch, &headSeq, &headHash, &closureEpoch, &closureSeq, &closureHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the closed security signal partition: %w", err)
	}
	if reason := closureDisagrees(old, headEpoch, headSeq, headHash, closureEpoch, closureSeq, closureHash); reason != "" {
		return nil, &Break{Partition: partition, Epoch: 1, PartitionSeq: 1, Reason: reason}, nil
	}
	var anchor securityaudit.Hash
	copy(anchor[:], closureHash)
	return &anchor, nil, nil
}

// closureDisagrees answers why the closure record of a closed old partition
// does not stand for its head, or "" when it does: a closed head does not move,
// so the record must name the head's epoch, last row and hash.
func closureDisagrees(old string, headEpoch, headSeq int64, headHash []byte, closureEpoch, closureSeq *int64, closureHash []byte) string {
	switch {
	case closureEpoch == nil || closureSeq == nil || len(closureHash) != len(securityaudit.Hash{}):
		return fmt.Sprintf("the closure record of partition %s is missing", old)
	case *closureEpoch != headEpoch || *closureSeq != headSeq || !bytes.Equal(closureHash, headHash):
		return fmt.Sprintf("the closure record of partition %s does not match its head", old)
	}
	return ""
}

// closedHeadSQL reads a head of the old form with its closure record.
const closedHeadSQL = `
SELECT h.closed_to, h.epoch, h.last_seq, h.last_hash, c.last_epoch, c.last_seq, c.last_hash
  FROM elitea_runtime.security_signal_heads AS h
  LEFT JOIN elitea_runtime.security_signal_chain_closures AS c ON c.partition = h.partition
 WHERE h.partition = $1`

// checkClosed checks a partition the switch closed: its closure record must
// stand for its head. A partition that is open, or has no head, passes.
func checkClosed(ctx context.Context, db DB, partition string) (*Break, error) {
	var (
		closedTo                 *string
		headEpoch, headSeq       int64
		headHash, closureHash    []byte
		closureEpoch, closureSeq *int64
	)
	err := db.QueryRow(ctx, closedHeadSQL, partition).Scan(&closedTo, &headEpoch, &headSeq, &headHash, &closureEpoch, &closureSeq, &closureHash)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && closedTo == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the closed security signal head: %w", err)
	}
	if reason := closureDisagrees(partition, headEpoch, headSeq, headHash, closureEpoch, closureSeq, closureHash); reason != "" {
		return &Break{Partition: partition, Epoch: headEpoch, PartitionSeq: headSeq, Reason: reason}, nil
	}
	return nil, nil
}
