package auditexport

// The predecessor lookups of the chain check (chaincheck.go), one statement
// per stream. Each takes three parallel arrays ($1 partitions, $2 epochs,
// $3 sequences) and returns, for each position asked, (partition, epoch,
// seq, hash, pruned): hash NULL when no such row is stored, pruned true when
// retention's anchor is past it. The signal ledger lookup reads epoch link
// rows too: a link is the predecessor of an epoch's first signal, and it is
// only compared, never exported.

// adminAuditChainSource reads centry.audit_events links from
// elitea_runtime.audit_events_chain. The predecessor at the retention prune
// anchor is its recorded hash (pruned_hash); one below the anchor is pruned.
var adminAuditChainSource = chainSource{
	cursorAnchor: true,
	// The chain after the switch starts at the hash of the last row of '0'.
	joinSQL: `SELECT last_hash FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0' AND closed_to = $1`,
	lookupSQL: `
SELECT k.p, k.e, k.s,
       coalesce(c.hash, CASE WHEN h.pruned_seq = k.s AND k.s > 0 THEN h.pruned_hash END),
       c.hash IS NULL AND coalesce(k.s < h.pruned_seq, false)
  FROM unnest($1::text[], $2::bigint[], $3::bigint[]) AS k(p, e, s)
  LEFT JOIN elitea_runtime.audit_events_chain AS c ON c.partition_key = k.p AND c.partition_seq = k.s
  LEFT JOIN elitea_runtime.audit_events_chain_heads AS h ON h.partition_key = k.p`,
}

// runStepsChainSource reads a run's step links from elitea_runtime.run_steps
// (partition "run:<run id>"). One position covers many run chains, so the
// cursor keeps no chain values.
var runStepsChainSource = chainSource{
	lookupSQL: `
SELECT k.p, k.e, k.s, r.hash, false
  FROM unnest($1::text[], $2::bigint[], $3::bigint[]) AS k(p, e, s)
  LEFT JOIN elitea_runtime.run_steps AS r
         ON k.p LIKE 'run:%' AND r.run_id = substr(k.p, 5) AND r.seq = k.s`,
}

// securityAuditChainSource reads security audit links from the outbox, or
// from the durable store once retention deleted the outbox row (the store is
// never deleted from).
var securityAuditChainSource = chainSource{
	lookupSQL: `
SELECT k.p, k.e, k.s, coalesce(o.hash, d.hash), false
  FROM unnest($1::text[], $2::bigint[], $3::bigint[]) AS k(p, e, s)
  LEFT JOIN elitea_runtime.security_audit_outbox AS o ON o.partition_key = k.p AND o.partition_seq = k.s
  LEFT JOIN elitea_identity.security_audit_events AS d ON d.partition_key = k.p AND d.partition_seq = k.s`,
}

// signalChainSource reads ledger links, epoch link rows included, from
// elitea_runtime.security_signals.
var signalChainSource = chainSource{
	epochs:       true,
	cursorAnchor: true,
	lookupSQL: `
SELECT k.p, k.e, k.s, s.hash, false
  FROM unnest($1::text[], $2::bigint[], $3::bigint[]) AS k(p, e, s)
  LEFT JOIN elitea_runtime.security_signals AS s
         ON s.partition = k.p AND s.epoch = k.e AND s.partition_seq = k.s`,
}
