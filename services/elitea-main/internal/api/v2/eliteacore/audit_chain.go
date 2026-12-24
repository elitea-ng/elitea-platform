package eliteacore

// The audit trail's chain verification (ADR-0042 decision 3, issue #1499):
//
//	GET /elitea_core/audit_chain_verify/administration?from=&limit=
//
// Shared migration 0206 hash-chains centry.audit_events; this route walks the
// chain from the retention prune anchor (or from `from`) and answers whether
// it holds, how many rows it checked, and the first break. It reads the same
// table as the four audit-trail reads in audit.go and takes the same gate,
// `models.admin.audit_trail.view` in administration mode. A STATIC
// `administration` segment, not `{mode}`: no other mode exists for it.
//
// The walk runs in one REPEATABLE READ, read-only transaction, so a retention
// pass that commits mid-walk cannot read as missing rows. No row content is
// returned or logged: a break names a chain position, a row id and a reason.
//
// A break an operator re-anchored (ADR-0058 E4.15b) is not a failure when
// its link verifies with the checkpoint public keys (WithChainLinkKeys): the
// walk continues after the acknowledged position, so `ok` is true when the
// rest of the chain holds, and `acknowledged_breaks` lists each one.

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type auditChainBreak struct {
	PartitionSeq int64  `json:"partition_seq"`
	RowID        *int64 `json:"row_id"`
	Reason       string `json:"reason"`
}

type auditChainReport struct {
	OK            bool             `json:"ok"`
	Partition     string           `json:"partition"`
	From          int64            `json:"from"`
	Checked       int64            `json:"checked"`
	HeadSeq       int64            `json:"head_seq"`
	PrunedThrough int64            `json:"pruned_through"`
	Truncated     bool             `json:"truncated"`
	NextFrom      *int64           `json:"next_from"`
	Unchained     int64            `json:"unchained"`
	Erased        int64            `json:"erased"`
	Break         *auditChainBreak `json:"break"`
	// AcknowledgedBreaks are the re-anchored breaks the walk skipped
	// (client contract 1.119); absent when there is none.
	AcknowledgedBreaks []chainlink.AcknowledgedBreak `json:"acknowledged_breaks,omitempty"`
}

// AuditChainVerify serves `GET /elitea_core/audit_chain_verify/administration`.
func (h *Handler) AuditChainVerify(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var from, limit int64
	if raw := query.Get("from"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 {
			apierr.Write(w, apierr.BadRequest("from must be a positive integer"))
			return
		}
		from = parsed
	}
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 || parsed > audit.MaxChainVerifyRows {
			apierr.Write(w, apierr.BadRequest("limit must be a whole number from 1 to 1000000"))
			return
		}
		limit = parsed
	}
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the audit trail store is not configured")
		return
	}

	ctx := r.Context()
	tx, err := h.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		auditReadFailed(w, "audit chain")
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	series, err := audit.VerifyChainSeriesFrom(ctx, tx, from, limit, h.chainLinkKeys)
	if errors.Is(err, audit.ErrChainNotInstalled) {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "the audit_events chain is not installed (shared migration 0206)")
		return
	}
	if err != nil {
		auditReadFailed(w, "audit chain")
		return
	}

	report := seriesReport(series)
	view := auditChainReport{
		OK: series.Break == nil, Partition: report.Partition, From: report.From, Checked: report.Checked,
		HeadSeq: report.HeadSeq, PrunedThrough: report.PrunedThrough, Truncated: report.Truncated,
		Unchained: report.Unchained, Erased: report.Erased, AcknowledgedBreaks: chainlink.Views(report.Acknowledged),
	}
	if report.Truncated && len(series.Reports) == 1 {
		next := report.NextFrom
		view.NextFrom = &next
	}
	if b := series.Break; b != nil {
		view.Break = &auditChainBreak{PartitionSeq: b.PartitionSeq, Reason: b.Reason}
		if b.Seq > 0 {
			rowID := b.Seq
			view.Break.RowID = &rowID
		}
	}
	writeJSON(w, http.StatusOK, view)
}

// seriesReport folds the walk of the chain across the switch into one report
// in the shape of the contract: the fields are those of the last partition
// walked (the old chain '0', or the chain it is closed to once the old one
// verified to its end), `checked`, `erased` and the acknowledged
// breaks add up over both, and `ok` is false for a break in either chain or in
// their join. When the new chain is longer than `limit` the report is
// truncated without a next_from: the new chain is walked from its start.
func seriesReport(series audit.ChainSeries) audit.ChainReport {
	if len(series.Reports) == 0 {
		return audit.ChainReport{Partition: audit.ChainPartition}
	}
	out := series.Reports[len(series.Reports)-1]
	for _, r := range series.Reports[:len(series.Reports)-1] {
		out.Checked += r.Checked
		out.Erased += r.Erased
		out.Acknowledged = append(append([]chainlink.Acknowledgement{}, r.Acknowledged...), out.Acknowledged...)
	}
	return out
}
