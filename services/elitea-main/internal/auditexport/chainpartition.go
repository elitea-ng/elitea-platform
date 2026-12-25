package auditexport

// The chain partition of the admin audit stream across the switch (ADR-0068).
//
// The stream has one position per sink, and the cursor keeps the sequence and
// hash of the last settled event, not its partition. Before the switch every
// event is in chain partition "0"; after it the events are in the partition
// "0" is closed to (the nil GUID). Checkpoints, links and the chain check must
// name the partition the cursor's values belong to, so it is read back from the
// chain: the row at (sequence, hash) in "0" or in the partition "0" is closed
// to, or the prune anchor of either. A cursor that matches none (a fresh one,
// or values the chain no longer holds) is "0".

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// adminChainPartitionSQL reads the partition of the chain values $1 (sequence)
// and $2 (hash).
var adminChainPartitionSQL = `SELECT ` + adminChainPartitionExpr("$1::bigint", "$2::bytea")

// adminChainPartitionExpr is the SQL of that lookup for the sequence and the
// hash given as SQL expressions; it yields a partition key, never NULL.
func adminChainPartitionExpr(seq, hash string) string {
	const parts = `SELECT '0' UNION SELECT closed_to FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0' AND closed_to IS NOT NULL`
	return `coalesce(
       (SELECT x.partition_key FROM elitea_runtime.audit_events_chain x
         WHERE x.partition_seq = ` + seq + ` AND x.hash = ` + hash + `
           AND x.partition_key IN (` + parts + `)
         LIMIT 1),
       (SELECT h.partition_key FROM elitea_runtime.audit_events_chain_heads h
         WHERE h.pruned_seq > 0 AND h.pruned_seq = ` + seq + ` AND h.pruned_hash = ` + hash + `
           AND h.partition_key IN (` + parts + `)
         LIMIT 1),
       '0')`
}

// adminChainPartition is the chain partition of the cursor's last chain values
// of the admin audit stream; "0" when there are none or none match.
func adminChainPartition(ctx context.Context, db RowQuerier, seq *int64, hash []byte) string {
	if seq == nil || len(hash) == 0 {
		return "0"
	}
	var partition string
	if err := db.QueryRow(ctx, adminChainPartitionSQL, *seq, hash).Scan(&partition); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "0"
	}
	if partition == "" {
		return "0"
	}
	return partition
}
