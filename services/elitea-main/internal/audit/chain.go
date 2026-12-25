package audit

// The hash chain over centry.audit_events (ADR-0042 decision 3, issue #1499).
//
// Shared migration 0206 chains every inserted row in its inserting
// transaction with an AFTER INSERT trigger that writes the row's link to the
// side table elitea_runtime.audit_events_chain, so the batched recorder in this
// package, the browser session relay and the cloud executor attestation are
// all chained without each carrying a copy of the logic. The link is
// securityaudit.ChainHash: sha256(prev_hash || canonical), where canonical is
// centry.audit_event_canonical(row, partition, seq). This file verifies it with
// securityaudit.ChainVerifier, reading the canonical form from that same
// function so the bytes hashed and the bytes checked cannot drift apart.
//
// Rows written before 0206 have no link and are counted, not checked. Retention deletes the oldest rows as a contiguous prefix and moves
// the head's prune anchor in the same statement
// (services/elitea-scheduler/internal/auditretention), so verification starts
// at the anchor rather than reporting the deleted prefix as missing.
//
// A row whose hashed email was erased through the recorded exception of
// shared 0345 (ADR-0058 E11.1c, erasure.go) cannot have its content hash
// recomputed: the walk checks its link only (securityaudit
// ChainVerifier.CheckLink), then compares the row's content as it is now
// with the residual hash its erasure record stored, and counts it in
// ChainReport.Erased. A later change of another column of such a row is
// therefore still a break.
//
// A break an operator re-anchored (ADR-0058 E4.15a/b) is not a failure when
// its signed link verifies with the checkpoint public keys: the walk lists
// it in ChainReport.Acknowledged and continues from the acknowledged row,
// as from a prune anchor (package chainlink decides, for every verifier).

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ChainPartition is the one partition of the audit_events chain: the
// platform partition, as in the security audit. Migration 0206 says why the
// chain is not split per project.
var ChainPartition = securityaudit.PartitionKeyFor(0)

// DefaultChainVerifyRows and MaxChainVerifyRows bound one verification
// request. A longer chain is verified in steps, each starting where the
// previous one stopped.
const (
	DefaultChainVerifyRows = 100_000
	MaxChainVerifyRows     = 1_000_000
	chainVerifyPage        = 1000
)

// ChainReport is the result of one verification.
type ChainReport struct {
	Partition string
	// From is the first partition_seq checked.
	From int64
	// Checked counts the rows that verified.
	Checked int64
	// HeadSeq is the chain head when the verification started.
	HeadSeq int64
	// PrunedThrough is the last partition_seq retention deleted (0: none).
	PrunedThrough int64
	// Truncated is true when the row limit stopped the walk before the head;
	// NextFrom is then where to continue.
	Truncated bool
	NextFrom  int64
	// Unchained counts rows written before the chain existed.
	Unchained int64
	// Erased counts rows whose hashed email was erased through the recorded
	// exception of shared 0345 (ADR-0058 E11.1c): their link was checked,
	// their content cannot be. Not counted in Checked.
	Erased int64
	// Break is the first place the chain does not verify; nil when it holds.
	// Break.Seq is the row id.
	Break *securityaudit.Break
	// Acknowledged lists the breaks a signed re-anchor acknowledged
	// (ADR-0058 E4.15b), in chain order: the walk resumed after each one's
	// acknowledged position, and the rows from the break to it are not
	// checked.
	Acknowledged []chainlink.Acknowledgement
}

// ChainDB is what VerifyChain reads through: a transaction, so every page
// and the head come from one snapshot.
type ChainDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ErrChainNotInstalled reports a database without migration 0206.
var ErrChainNotInstalled = errors.New("the audit_events chain is not installed")

const chainHeadSQL = `
SELECT last_seq, pruned_seq, pruned_hash
  FROM elitea_runtime.audit_events_chain_heads
 WHERE partition_key = $1`

const chainUnchainedSQL = `
SELECT count(*) FROM centry.audit_events e
 WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_events_chain c WHERE c.audit_id = e.id)`

const chainAnchorSQL = `
SELECT hash FROM elitea_runtime.audit_events_chain WHERE partition_key = $1 AND partition_seq = $2`

// chainPageSQL reads one page of links with their row's canonical text.
// The two %s are the erased flag (chainErasedSQL) and whether an erased
// row's content still matches its record (chainResidualSQL); false and true
// on a database without the erasure record of shared 0345.
const chainPageSQL = `
SELECT c.audit_id, c.partition_key, c.partition_seq,
       CASE WHEN e.id IS NULL THEN NULL
            ELSE centry.audit_event_canonical(e, c.partition_key, c.partition_seq) END,
       c.prev_hash, c.hash, %s, %s
  FROM elitea_runtime.audit_events_chain c
  LEFT JOIN centry.audit_events e ON e.id = c.audit_id
 WHERE c.partition_key = $1 AND c.partition_seq >= $2
 ORDER BY c.partition_seq
 LIMIT $3`

// chainErasedSQL: the row is stored, has an erasure record, and every column
// the record names is NULL in it. A record whose columns hold a value again
// does not excuse the row: it is checked in full.
const chainErasedSQL = `EXISTS (
           SELECT 1 FROM elitea_runtime.audit_events_chain_erasures x
            WHERE x.audit_id = c.audit_id AND e.id IS NOT NULL
              AND (NOT 'user_email' = ANY (x.erased_columns) OR e.user_email IS NULL)
              AND (NOT 'entity_name' = ANY (x.erased_columns) OR e.entity_name IS NULL))`

// chainResidualSQL: the content left after the erasure is the content the
// erasure record hashed, so a later change of any other column of an erased
// row is a break. Read only for an erased row.
const chainResidualSQL = `COALESCE((
           SELECT x.residual_hash = sha256(convert_to(centry.audit_event_canonical(e, c.partition_key, c.partition_seq), 'UTF8'))
             FROM elitea_runtime.audit_events_chain_erasures x
            WHERE x.audit_id = c.audit_id AND e.id IS NOT NULL), true)`

// VerifyChain recomputes the chain from partition_seq from (0: from the
// prune anchor) over at most limit rows (0: DefaultChainVerifyRows) and
// reports the first break. Run it in a REPEATABLE READ transaction: a
// retention pass that commits between two pages would otherwise read as
// missing rows. It holds no checkpoint public key, so a re-anchored break
// is still reported (VerifyChainAcknowledging).
func VerifyChain(ctx context.Context, db ChainDB, from, limit int64) (ChainReport, error) {
	return VerifyChainAcknowledging(ctx, db, from, limit, nil)
}

// VerifyChainAcknowledging is VerifyChain that resumes from a re-anchor
// (ADR-0058 E4.15b, package chainlink): a break that a link signed with a
// key of keys acknowledges is listed in ChainReport.Acknowledged, the row
// at the acknowledged position becomes the anchor, and the walk goes on
// after it. A link that does not verify leaves the break, with the reason.
func VerifyChainAcknowledging(ctx context.Context, db ChainDB, from, limit int64, keys chainlink.KeySource) (ChainReport, error) {
	return VerifyChainPartition(ctx, db, ChainPartition, from, limit, keys)
}

// VerifyChainPartition is VerifyChainAcknowledging for one partition: '0', the
// chain before the switch, or the GUID it is closed to (ADR-0068), whose rows
// are hashed in form v5.
func VerifyChainPartition(ctx context.Context, db ChainDB, partition string, from, limit int64, keys chainlink.KeySource) (ChainReport, error) {
	if db == nil {
		return ChainReport{}, errors.New("audit chain verify needs a database")
	}
	if from < 0 || limit < 0 || limit > MaxChainVerifyRows {
		return ChainReport{}, fmt.Errorf("from must be 0 or more and limit from 0 to %d", MaxChainVerifyRows)
	}
	if limit == 0 {
		limit = DefaultChainVerifyRows
	}
	report := ChainReport{Partition: partition}

	var installed bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.audit_events_chain_heads') IS NOT NULL`).Scan(&installed); err != nil {
		return report, fmt.Errorf("check the audit chain: %w", err)
	}
	if !installed {
		return report, ErrChainNotInstalled
	}
	var prunedHash []byte
	err := db.QueryRow(ctx, chainHeadSQL, partition).Scan(&report.HeadSeq, &report.PrunedThrough, &prunedHash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// No head: nothing was ever chained.
		prunedHash = securityaudit.ZeroHash[:]
	case err != nil:
		return report, fmt.Errorf("read the audit chain head: %w", err)
	}
	if err := db.QueryRow(ctx, chainUnchainedSQL).Scan(&report.Unchained); err != nil {
		return report, fmt.Errorf("count unchained audit events: %w", err)
	}
	var erasures bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.audit_events_chain_erasures') IS NOT NULL`).Scan(&erasures); err != nil {
		return report, fmt.Errorf("check the audit chain erasures: %w", err)
	}
	pageSQL := fmt.Sprintf(chainPageSQL, "false", "true")
	if erasures {
		pageSQL = fmt.Sprintf(chainPageSQL, chainErasedSQL, chainResidualSQL)
	}

	// The anchor: the prune anchor when starting at it, else the hash of the
	// row before from.
	report.From = report.PrunedThrough + 1
	anchor, err := toHash(prunedHash)
	if err != nil {
		return report, fmt.Errorf("the audit chain prune anchor: %w", err)
	}
	links := &chainlink.Resolver{Stream: chainlink.StreamAdminAudit, Partition: partition, Keys: keys}
	if from > report.From {
		report.From = from
		// A start inside a re-anchored range starts after its acknowledged
		// row, as the full walk would.
		d, err := links.Covering(ctx, db, chainlink.Position{Sequence: from - 1})
		if err != nil {
			return report, err
		}
		what := "the row before from"
		// Only a range that holds from is skipped: one that ends at from-1
		// skips nothing and is not this walk's to report.
		if d.Verdict == chainlink.Acknowledged && d.Link.Acknowledged.Sequence+1 > from {
			report.Acknowledged = append(report.Acknowledged, d.Acknowledgement())
			report.From, what = d.Link.Acknowledged.Sequence+1, "the acknowledged row of a re-anchor"
		}
		var brk *securityaudit.Break
		if anchor, brk, err = chainAnchorAt(ctx, db, partition, report.From-1, what); err != nil || brk != nil {
			report.Break = brk
			return report, err
		}
	}
	w := &chainWalk{db: db, partition: partition, pageSQL: pageSQL, report: &report, limit: limit, links: links}
	w.restart(report.From, anchor)
	for {
		brk, observed, err := w.run(ctx)
		if err != nil || brk == nil {
			report.Checked = w.checked + w.verifier.Checked()
			return report, err
		}
		resumed, err := w.resume(ctx, brk, observed)
		if err != nil {
			return report, err
		}
		if !resumed {
			report.Checked = w.checked + w.verifier.Checked()
			report.Break = brk
			return report, nil
		}
	}
}

// chainAnchorAt reads the stored hash of the row at seq, the anchor of a
// walk that starts after it; a missing row or a bad hash is a break.
func chainAnchorAt(ctx context.Context, db ChainDB, partition string, seq int64, what string) (securityaudit.Hash, *securityaudit.Break, error) {
	var hash []byte
	err := db.QueryRow(ctx, chainAnchorSQL, partition, seq).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return securityaudit.Hash{}, &securityaudit.Break{PartitionSeq: seq, Reason: "row missing: " + what + " is not stored"}, nil
	}
	if err != nil {
		return securityaudit.Hash{}, nil, fmt.Errorf("read the anchor row: %w", err)
	}
	anchor, err := toHash(hash)
	if err != nil {
		return securityaudit.Hash{}, &securityaudit.Break{PartitionSeq: seq, Reason: "hash length is wrong"}, nil
	}
	return anchor, nil, nil
}

// chainWalk is one VerifyChainAcknowledging walk: the verifier of the
// current stretch (from the start, or from the last re-anchor), the rows
// walked so far, and the rows checked by earlier stretches.
type chainWalk struct {
	db        ChainDB
	partition string
	pageSQL   string
	report    *ChainReport
	links     *chainlink.Resolver
	limit     int64
	walked    int64
	checked   int64
	next      int64
	verifier  *securityaudit.ChainVerifier
}

func (w *chainWalk) restart(from int64, anchor securityaudit.Hash) {
	if w.verifier != nil {
		w.checked += w.verifier.Checked()
	}
	w.next = from
	w.verifier = securityaudit.NewChainVerifierWith(w.partition, from, anchor,
		func(row securityaudit.StoredRow) ([]byte, error) {
			if row.Event == nil {
				return nil, errors.New("row missing: the link's audit row is not stored")
			}
			return row.Event, nil
		})
}

// resume asks whether brk is acknowledged and, when it is, restarts the
// walk after the acknowledged position. observed is the stored row the
// walk saw the break at (0: none). A refused link adds its reason to brk.
func (w *chainWalk) resume(ctx context.Context, brk *securityaudit.Break, observed int64) (bool, error) {
	d, err := w.links.Decide(ctx, w.db, chainlink.Break{At: chainlink.Position{Sequence: brk.PartitionSeq}, Observed: chainlink.Position{Sequence: observed}})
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
	at := d.Link.Acknowledged.Sequence
	anchor, missing, err := chainAnchorAt(ctx, w.db, w.partition, at, "the acknowledged row of a re-anchor")
	if err != nil {
		return false, err
	}
	if missing != nil {
		*brk = *missing
		return false, nil
	}
	w.report.Acknowledged = append(w.report.Acknowledged, d.Acknowledgement())
	w.restart(at+1, anchor)
	return true, nil
}

// run walks pages from w.next until a break, the head or the row limit. It
// returns the break and the stored row it was seen at.
func (w *chainWalk) run(ctx context.Context) (*securityaudit.Break, int64, error) {
	report, verifier := w.report, w.verifier
	for w.walked < w.limit {
		page := min(int64(chainVerifyPage), w.limit-w.walked)
		rows, err := w.db.Query(ctx, w.pageSQL, w.partition, w.next, page)
		if err != nil {
			return nil, 0, fmt.Errorf("read audit events: %w", err)
		}
		n := int64(0)
		for rows.Next() {
			var (
				row       securityaudit.StoredRow
				canonical *string
				erased    bool
				residual  bool
			)
			if err := rows.Scan(&row.Seq, &row.PartitionKey, &row.PartitionSeq, &canonical, &row.PrevHash, &row.Hash, &erased, &residual); err != nil {
				rows.Close()
				return nil, 0, fmt.Errorf("scan audit events: %w", err)
			}
			if canonical != nil {
				row.Event = []byte(*canonical)
			}
			n++
			w.walked++
			check := verifier.Check
			if erased {
				check = verifier.CheckLink
			}
			broken := check(row)
			if broken == nil && erased && !residual {
				broken = &securityaudit.Break{Seq: row.Seq, PartitionSeq: row.PartitionSeq,
					Reason: "hash does not match: the erased row's remaining content differs from its erasure record"}
			}
			if broken != nil {
				rows.Close()
				return broken, row.PartitionSeq, nil
			}
			if erased {
				report.Erased++
			}
			w.next = row.PartitionSeq + 1
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, fmt.Errorf("read audit events: %w", err)
		}
		if n < page {
			// The walk ran out of rows. Rows missing after the last stored one
			// are invisible to it; the head says how far the chain must reach.
			if last := verifier.Next() - 1; last < report.HeadSeq {
				return &securityaudit.Break{PartitionSeq: verifier.Next(),
					Reason: fmt.Sprintf("row missing: the chain head is at partition_seq %d", report.HeadSeq)}, 0, nil
			}
			return nil, 0, nil
		}
	}
	if verifier.Next()-1 < report.HeadSeq {
		report.Truncated = true
		report.NextFrom = verifier.Next()
	}
	return nil, 0, nil
}

func toHash(raw []byte) (securityaudit.Hash, error) {
	var out securityaudit.Hash
	if len(raw) != len(out) {
		return out, fmt.Errorf("hash has length %d", len(raw))
	}
	copy(out[:], raw)
	return out, nil
}

// ChainSeries is the result of verifying the chain of centry.audit_events from
// its first event to its last, across the switch: the old partition, then the
// partition it was closed to.
type ChainSeries struct {
	// Reports are the partitions in order: '0', then the successor if the
	// switch closed '0'.
	Reports []ChainReport
	// Linked is true when the successor's first event names the hash of the last
	// event of the old chain (the closing event), so the two chains are one.
	// It is false when there is no successor.
	Linked bool
	// Break is the first break of any partition, or the break of the link.
	Break *securityaudit.Break
}

const (
	chainSwitchStoredSQL = `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'elitea_runtime.audit_events_chain_heads'::regclass AND attname = 'closed_to' AND NOT attisdropped)`
	chainClosedToSQL     = `SELECT closed_to, last_hash FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = $1`
	// chainOpeningSQL reads the previous hash of the first link of the
	// successor: the switch starts its head at the hash of the closing event of
	// the old chain, so the link hash covers it.
	chainOpeningSQL = `SELECT prev_hash FROM elitea_runtime.audit_events_chain WHERE partition_key = $1 AND partition_seq = 1`
)

// VerifyChainSeries verifies the old chain and, when the switch closed it, the
// chain it goes on in, and that the second starts at the end of the first.
// limit applies to each partition (0: DefaultChainVerifyRows).
func VerifyChainSeries(ctx context.Context, db ChainDB, limit int64, keys chainlink.KeySource) (ChainSeries, error) {
	return VerifyChainSeriesFrom(ctx, db, 0, limit, keys)
}

// VerifyChainSeriesFrom is VerifyChainSeries with the walk of the old chain
// starting at partition_seq from (0: the prune anchor), to continue a walk
// that a limit stopped. The successor is always walked from its start.
func VerifyChainSeriesFrom(ctx context.Context, db ChainDB, from, limit int64, keys chainlink.KeySource) (ChainSeries, error) {
	var series ChainSeries
	first, err := VerifyChainPartition(ctx, db, ChainPartition, from, limit, keys)
	series.Reports = append(series.Reports, first)
	if err != nil || first.Break != nil || first.Truncated {
		series.Break = first.Break
		return series, err
	}
	// A database before shared 0432 has no closed_to: nothing was closed.
	var switched bool
	if err := db.QueryRow(ctx, chainSwitchStoredSQL).Scan(&switched); err != nil {
		return series, fmt.Errorf("check the audit chain successor: %w", err)
	}
	if !switched {
		return series, nil
	}
	var closedTo *string
	var last []byte
	switch err := db.QueryRow(ctx, chainClosedToSQL, ChainPartition).Scan(&closedTo, &last); {
	case errors.Is(err, pgx.ErrNoRows), err == nil && closedTo == nil:
		return series, nil
	case err != nil:
		return series, fmt.Errorf("read the audit chain successor: %w", err)
	}
	next, err := VerifyChainPartition(ctx, db, *closedTo, 0, limit, keys)
	series.Reports = append(series.Reports, next)
	if err != nil || next.Break != nil {
		series.Break = next.Break
		return series, err
	}
	if next.PrunedThrough >= 1 {
		// Retention removed the first event of the new chain, which held the
		// link to the old one. Each chain verifies; their join is not shown.
		return series, nil
	}
	var prev []byte
	switch err := db.QueryRow(ctx, chainOpeningSQL, *closedTo).Scan(&prev); {
	case errors.Is(err, pgx.ErrNoRows):
		series.Break = &securityaudit.Break{PartitionSeq: 1, Reason: "the chain that '" + ChainPartition + "' is closed to has no first event"}
		return series, nil
	case err != nil:
		return series, fmt.Errorf("read the first link of the successor: %w", err)
	}
	// The head of the old chain is the closing event, which was its last row
	// before the switch wrote the first row of the new one. The link's hash
	// covers prev, and the walk above checked the hash.
	if !bytes.Equal(prev, last) {
		series.Break = &securityaudit.Break{PartitionSeq: 1, Reason: "the first event of the new chain does not follow the last event of the old chain"}
		return series, nil
	}
	series.Linked = true
	return series, nil
}
