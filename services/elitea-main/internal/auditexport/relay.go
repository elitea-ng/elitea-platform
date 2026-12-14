package auditexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DB is the slice of *pgxpool.Pool the relay uses. Acquire gives the relay a
// connection of its own for the session advisory lock that keeps one replica
// relaying at a time.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Acquire(ctx context.Context) (*pgxpool.Conn, error)
}

// RowQuerier reads one row: a pool, a connection or a transaction.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Relay defaults.
const (
	DefaultInterval      = 5 * time.Second
	DefaultBatchSize     = 200
	DefaultExportTimeout = 30 * time.Second
	maxBatchSize         = 5000

	// StreamAdminAudit is the cursor stream of centry.audit_events.
	StreamAdminAudit = "admin_audit"
	// StreamSecurityAudit names the security audit outbox in metrics.
	StreamSecurityAudit = "security_audit"
	// StreamRunSteps is the cursor stream of elitea_runtime.run_steps
	// (ADR-0042 decision 1, #1499).
	StreamRunSteps = "run_steps"
)

// ErrCursorMoved reports that a sink's position changed under the relay
// between its read and its compare-and-set: another replica relayed the same
// rows. The rows were delivered (at least once); the pass stops.
var ErrCursorMoved = errors.New("audit export cursor moved under the relay")

var sinkNameRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// AuditEventsConfig configures AuditEventsRelay.
type AuditEventsConfig struct {
	// Sinks each get their own persisted position. Names must be unique and
	// match ^[a-z0-9_]{1,64}$. A fixed set: the relay makes their operator
	// records and retires the operator records it does not name, on every
	// pass. Ignored when Provider is set.
	Sinks []Sink
	// Provider, when set, gives the sinks at the start of every pass (the
	// dynamic sink set of E4.1a, sink_set.go). The records are its to keep:
	// the relay neither makes nor retires them.
	Provider SinkProvider
	// FromBeginning exports the whole existing table the first time a sink
	// runs. The default starts at the end of the table, so enabling export
	// (or adding a sink) does not replay history into the SIEM.
	FromBeginning bool
	Interval      time.Duration
	BatchSize     int
	Timeout       time.Duration
	Logger        *slog.Logger
	// Chain is what the chain continuity check raises with and verifies
	// epoch links with (chaincheck.go).
	Chain ChainCheck
	// CheckpointInterval is how often Run sends signed chain checkpoints
	// (checkpoint.go). Zero is DefaultCheckpointInterval; negative turns
	// them off (tests that count deliveries).
	CheckpointInterval time.Duration
	// SignalsVariable is ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED (nil: unset),
	// the first input of the per-sink signal switch (signals_switch.go).
	// Read by the signal relay only.
	SignalsVariable *bool
	// Referencer applies each sink's content level to the signal stream
	// (signal_reference.go, ADR-0058 E7.1a). Nil on the other streams; on
	// the signal stream nil is a missing signing key with no step reads, so
	// a sink above metadata gets content_unavailable labels and no token.
	Referencer *SignalReferencer
	// Excerpter builds the excerpts of the excerpt content level
	// (signal_excerpt.go, ADR-0058 E7.2c). Nil on the other streams; on the
	// signal stream nil reads no stored part, so an excerpt candidate gets
	// the unreadable label and no excerpt.
	Excerpter *SignalExcerpter
}

// AuditEventsRelay tails centry.audit_events and sends new rows to each sink.
//
// # Order and completeness
//
// Rows are read in (export_txid, id) order, where export_txid is the
// inserting transaction (0196), and only rows whose transaction is older than
// pg_snapshot_xmin of the reading statement's snapshot: every transaction
// below that bound has ended, so the set of such rows is final and no row
// can later appear behind a position the relay has passed. An id cursor
// alone cannot promise that: ids are taken at insert and become visible at
// commit, on several replicas, so a lower id can commit after a higher one
// was exported. The price is latency: a long-running write transaction
// anywhere in the cluster holds the bound back, and export waits for it (the
// lag alert shows it). Rows from before 0196 have export_txid 0 and are read
// first, by id.
//
// # Positions
//
// Each sink is a record in elitea_runtime.audit_export_sinks (0305), and has
// a row per stream and chain partition in elitea_runtime.audit_export_cursors,
// keyed by (stream, sink_id, partition_key), with its own position, so a
// healthy sink receives each row once while another sink is down, and the
// failing sink resumes from where it stopped. A position moves past a row
// only after the sink settled it (accepted, or dead-lettered by the
// pipeline), so a crash or an outage re-sends and never skips.
//
// admin_audit and run_steps have one position per sink (the empty partition_key).
// A partitioned stream (streamSpec.partitioned; the signal stream of E0.8a,
// issue 2335) has one position per partition: a pass serves its partitions
// round robin, one batch each per round, and a partition whose batch fails
// stops for the rest of the pass while the others keep moving (E11.2b, issue
// 2711).
//
// # delivery_seq
//
// The sink record's delivery_seq_next is the sink's one delivery_seq counter:
// the highest value handed out (0: none yet). A batch read for a partition is
// stamped c+1 .. c+k, where c is the counter read with the position. After
// the send, one short transaction locks the sink row, checks that the counter
// still equals c, adds the number of settled events, and moves the
// partition's cursor with its compare-and-set and the last value settled
// (delivered, or dead-lettered). The batches of one sink are serialised
// across streams and replicas by the sink lock (exportPartitionBatch), so
// the check fails only when a lock session was lost mid-send.
// If the counter moved (another partition, or another replica, recorded a
// delivery in between), nothing is recorded and the batch is read and sent
// again with new values: a lost race re-sends, it never renumbers what was
// recorded. The values are therefore monotonic and gap-free per sink across
// partitions, streams and replicas; a value is missing at the receiver only
// when its event was dead-lettered (settled, never delivered) or lost.
//
// # No transaction across the network
//
// A pass reads the position and rows with plain statements, sends, and then
// records with the transaction above. Nothing is locked while the receiver
// is being called. One replica relays at a time because it holds a
// session-level advisory lock on a dedicated connection; if that connection
// is lost, another replica may take over mid-pass, and the compare-and-sets
// then refuse the stale replica's record (its rows were delivered twice,
// which at-least-once allows).
type AuditEventsRelay struct {
	db   DB
	cfg  AuditEventsConfig
	spec streamSpec
	// gate is the per-sink signal switch; nil on the other streams.
	gate *signalGate
	// chain checks each batch's links before it is sent; nil on a stream
	// without chain fields.
	chain *chainChecker

	// pass serialises Drain within the process; the advisory lock does so
	// across replicas.
	pass     sync.Mutex
	mu       sync.Mutex
	lockConn *pgx.Conn
	// sinkConn is the session of the sink locks the relay holds, and
	// sinkHeld the keys taken on it and not yet released (sink_lock.go):
	// the session would grant one key twice.
	sinkConn *pgx.Conn
	sinkHeld map[int64]bool

	// lastCheckpoint is when Run last ran Checkpoint; dropped the current
	// missing-key episode (checkpoint.go).
	lastCheckpoint time.Time
	// checkpointRetry names the sinks the last checkpoint pass skipped as
	// busy: the next tick runs their checkpoint again (retryCheckpoints).
	checkpointRetry map[string]bool
	dropped         checkpointDropped
}

// streamSpec is what differs between the tables a relay tails: the stream
// name of its cursors and metrics, and the statements that read it in
// (export_txid, id) order.
type streamSpec struct {
	stream string
	// partitioned streams keep one position per chain partition; the others
	// keep one position per sink, the empty partition_key.
	partitioned bool
	// newestSQL selects the newest (export_txid, id) of the table, for a
	// new sink's start position. A partitioned stream selects
	// (partition_key, export_txid, id): the newest row of each partition,
	// whose partition_key is never empty.
	newestSQL string
	// legacySQL reads rows from before the table had export_txid ($1 id,
	// $2 limit); empty when every row has one. Never set on a partitioned
	// stream.
	legacySQL string
	// rowsSQL reads rows after a position whose transaction ended ($1 txid,
	// $2 id, $3 limit, and on a partitioned stream $4 the partition).
	rowsSQL string
	scan    func(pgx.Rows) ([]Event, []position, error)
	// scanWith, when set, replaces scan: it is called once per batch,
	// before the rows are read, and returns the scan for that batch (the
	// signal stream reads its address form with it).
	scanWith func(ctx context.Context, db RowQuerier) (func(pgx.Rows) ([]Event, []position, error), error)
	// chainOrdered streams keep the chain position (epoch, partition_seq)
	// in (last_txid, last_id), in place of (export_txid, id): their rows
	// are appended under a partition lock held to commit, so chain order is
	// commit order (signals.go). Their start positions come from
	// ensureChainCursorsSQL, and positions of a partition that no longer
	// exists are dropped (dropGonePartitionsSQL).
	chainOrdered bool
	// prepare, when set, completes a scanned batch with what needs the
	// database (the signal stream resolves its actors).
	prepare func(ctx context.Context, db RowQuerier, events []Event) error
	// chain, when set, is the stream's chain continuity check (E4.8a).
	chain *chainSource
	// chainPartition is the one chain partition a position of a stream of
	// one position covers (admin_audit); a partitioned stream's position
	// covers its own partition.
	chainPartition string
	// checkpointOnly relays read no rows: they only sign checkpoints over
	// positions another deliverer keeps (security_audit, issue 3331).
	checkpointOnly bool
}

// headsSQL selects (partition_key, export_txid, id): the newest row of each
// partition, or for a stream of one position the newest row under the empty key.
func (s streamSpec) headsSQL() string {
	if s.partitioned {
		return s.newestSQL
	}
	return `SELECT ''::text AS partition_key, n.export_txid, n.id FROM (` + s.newestSQL + `) AS n`
}

var adminAuditSpec = streamSpec{
	stream: StreamAdminAudit,
	newestSQL: `SELECT export_txid, id FROM centry.audit_events
     WHERE export_txid <> 0
     ORDER BY export_txid DESC, id DESC
     LIMIT 1`,
	legacySQL: selectLegacyRowsSQL,
	rowsSQL:   selectRowsSQL,
	scan:      scanAuditRows,
	// actor.email is the account's current email, not the stored copy
	// (audit_identity.go).
	prepare:        resolveAuditActorEmails,
	chain:          &adminAuditChainSource,
	chainPartition: "0",
}

// NewAuditEventsRelay validates the configuration and tails
// centry.audit_events.
func NewAuditEventsRelay(db DB, cfg AuditEventsConfig) (*AuditEventsRelay, error) {
	return newTableRelay(db, cfg, adminAuditSpec)
}

// NewRunStepsRelay is the same relay over elitea_runtime.run_steps: each
// step record goes to every sink as a run_step event, with its own position
// per sink (stream run_steps), in commit-safe order.
func NewRunStepsRelay(db DB, cfg AuditEventsConfig) (*AuditEventsRelay, error) {
	return newTableRelay(db, cfg, runStepsSpec)
}

func newTableRelay(db DB, cfg AuditEventsConfig, spec streamSpec) (*AuditEventsRelay, error) {
	if db == nil {
		return nil, errors.New("audit events relay needs a database")
	}
	if cfg.Provider == nil {
		if len(cfg.Sinks) == 0 {
			return nil, errors.New("audit events relay needs a sink")
		}
		if err := checkSinkNames(cfg.Sinks); err != nil {
			return nil, err
		}
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.BatchSize > maxBatchSize {
		return nil, fmt.Errorf("audit events relay batch size must be at most %d", maxBatchSize)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultExportTimeout
	}
	if cfg.CheckpointInterval == 0 {
		cfg.CheckpointInterval = DefaultCheckpointInterval
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if _, checkpointed := checkpointSources[spec.stream]; checkpointed && cfg.CheckpointInterval > 0 &&
		cfg.Chain.Signer == nil && cfg.Chain.Dropped == nil {
		// Without the security signal subsystem there is no checkpoint key
		// and no way to report a missing one: say so once, at start-up, so
		// a receiver that sees no chain.checkpoint is not left guessing.
		cfg.Logger.Warn("auditexport: signed chain checkpoints are off: security signals are not installed, so there is no checkpoint signing key",
			"stream", spec.stream)
	}
	relay := &AuditEventsRelay{db: db, cfg: cfg, spec: spec}
	if spec.chain != nil {
		relay.chain = &chainChecker{db: db, stream: spec.stream, src: *spec.chain, check: cfg.Chain, logger: cfg.Logger}
	}
	return relay, nil
}

// checkSinkNames refuses a nil sink, a name outside sinkNameRe and a name
// given twice.
func checkSinkNames(sinks []Sink) error {
	seen := map[string]bool{}
	for _, sink := range sinks {
		if sink == nil {
			return errors.New("audit events relay: nil sink")
		}
		name := sink.Name()
		if !sinkNameRe.MatchString(name) {
			return fmt.Errorf("audit events relay: sink name %q must match %s", name, sinkNameRe)
		}
		if seen[name] {
			return fmt.Errorf("audit events relay: sink %q configured twice", name)
		}
		seen[name] = true
	}
	return nil
}

// passSinks is the sink set of one pass: the fixed set, or what the
// provider gives now.
func (r *AuditEventsRelay) passSinks(ctx context.Context) ([]Sink, error) {
	if r.cfg.Provider == nil {
		return r.cfg.Sinks, nil
	}
	sinks, err := r.cfg.Provider.Sinks(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkSinkNames(sinks); err != nil {
		return nil, err
	}
	return sinks, nil
}

// Run relays until ctx ends. A failure is logged and retried on the next tick.
func (r *AuditEventsRelay) Run(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.Interval)
	defer ticker.Stop()
	defer r.Close()
	for {
		if r.spec.checkpointOnly {
			// No rows to relay; the deliverer keeps the positions. The
			// stream's re-driven dead letters still go out here (E4.16).
			if _, err := r.Redrive(ctx); err != nil && ctx.Err() == nil {
				r.cfg.Logger.Warn("auditexport: dead letter re-drive pass failed; the marked rows stay marked", "stream", r.spec.stream, "err", err)
			}
		} else if _, err := r.Drain(ctx); err != nil && ctx.Err() == nil {
			r.cfg.Logger.Warn("auditexport: audit events relay pass failed; rows stay pending", "stream", r.spec.stream, "err", err)
		}
		if r.spec.stream == StreamSecuritySignals && r.cfg.Chain.Signer != nil {
			// E0.16b: the final checkpoint of each deleted project's
			// partition, before the scheduler removes it.
			if _, err := r.DeletedCheckpoints(ctx); err != nil && ctx.Err() == nil {
				r.cfg.Logger.Warn("auditexport: final checkpoint of a deleted project's partition failed; retried next pass", "err", err)
			}
		}
		// E4.13a: a deleted project's sinks go once their final checkpoint
		// is out. Every relay runs it (the signal relay may be off); the
		// statement is idempotent.
		if ok, err := r.holdLock(ctx); err == nil && ok {
			if names, err := DeleteGoneProjectSinks(ctx, r.db); err != nil && ctx.Err() == nil {
				r.cfg.Logger.Warn("auditexport: deleting the sinks of deleted projects failed; retried next pass", "err", err)
			} else if len(names) > 0 {
				r.cfg.Logger.Info("auditexport: deleted the export sinks of deleted projects", "count", len(names))
			}
		}
		if now := time.Now(); r.checkpointDue(now) {
			r.lastCheckpoint = now
			if _, err := r.Checkpoint(ctx); err != nil && ctx.Err() == nil {
				r.cfg.Logger.Warn("auditexport: chain checkpoint pass failed; retried next interval", "stream", r.spec.stream, "err", err)
			}
		} else if _, err := r.retryCheckpoints(ctx); err != nil && ctx.Err() == nil {
			r.cfg.Logger.Warn("auditexport: chain checkpoint of a sink that was busy failed; retried next interval", "stream", r.spec.stream, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Close releases the relay lock, so another replica can take over.
func (r *AuditEventsRelay) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropLockLocked()
	r.dropSinkSessionLocked()
}

func (r *AuditEventsRelay) dropLockLocked() {
	if r.lockConn != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		// Unlock first: closing the session releases the lock too, but only
		// once the server has noticed the backend exit, so a replica asking
		// right after would still find it held. Best effort; the close below
		// is the backstop.
		_, _ = r.lockConn.Exec(closeCtx, `SELECT pg_advisory_unlock($1)`, lockKey(r.spec.stream))
		_ = r.lockConn.Close(closeCtx) // ends the session, which releases the lock
		cancel()
		r.lockConn = nil
	}
}

// holdLock reports whether this relay holds the relay lock, taking it when
// free. false with no error means another replica holds it.
func (r *AuditEventsRelay) holdLock(ctx context.Context) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lockConn != nil {
		if err := r.lockConn.Ping(ctx); err == nil {
			return true, nil
		}
		// The session is gone, or unusable: so is the lock.
		r.dropLockLocked()
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("audit events export: acquire lock connection: %w", err)
	}
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, lockKey(r.spec.stream)).Scan(&ok); err != nil {
		conn.Release()
		return false, fmt.Errorf("audit events export: advisory lock: %w", err)
	}
	if !ok {
		conn.Release() // holds no lock: safe to return to the pool
		if len(r.sinkHeld) == 0 {
			// Not the leader: keep no sink session either.
			r.dropSinkSessionLocked()
		}
		return false, nil
	}
	// Take the connection out of the pool: it must never be handed to other
	// work while it holds the lock.
	r.lockConn = conn.Hijack()
	return true, nil
}

// position is a place in the export order: export_txid, then id.
type position struct{ txid, id int64 }

// sinkType is the type of an environment sink's record: each implicit sink
// is named after its type, and "decode" labels the dead letters of
// undecodable security outbox records (not a path out of the deployment).
// Migration 0305 seeds records with the same mapping in SQL;
// TestSinkTypeMatchesTheMigrationSeed keeps the two equal.
func sinkType(name string) string {
	switch name {
	case "otlp":
		return "otlp"
	case DecodeSinkName:
		return "internal"
	default:
		return "webhook"
	}
}

// ensureSinksSQL gives each configured environment sink its operator record
// ($1 names, $2 types, $3 enabled). A new row takes seeded_fresh from the
// install fact migration 0305 recorded (elitea_runtime.audit_export_install),
// never from the database as it is now: by the time the relay starts, the
// bootstrap administrator has signed in. A configured sink whose record the
// prune disabled (it had dead letters) is enabled again; an "internal" row is
// never enabled. Only a relay pass, which has the sink configured, runs this
// statement; the dead-letter path only inserts (ensureDeadLetterSinkSQL).
const ensureSinksSQL = `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh)
SELECT s.name, s.type, 'operator', $3::boolean,
       coalesce((SELECT fresh FROM elitea_runtime.audit_export_install), false)
  FROM unnest($1::text[], $2::text[]) AS s(name, type)
ON CONFLICT (name) DO UPDATE SET enabled = true, updated_at = clock_timestamp()
 WHERE $3::boolean AND NOT audit_export_sinks.enabled
   AND audit_export_sinks.origin = 'operator' AND audit_export_sinks.type <> 'internal'`

// positionStartSQL is the call that creates one start position through the
// owner function of shared 0391 (issue 3673): the app role has no INSERT on
// the positions, and the function refuses a start past the stream's head.
// It is true when it created the position. The callers evaluate it on the
// rows of a MATERIALIZED candidate list, so it runs only on rows every other
// condition admitted, and select one row per position created.
func positionStartSQL(stream, sink, partition, txid, id string) string {
	return `elitea_runtime.audit_export_position_start(` + stream + `, ` + sink + `, ` + partition + `, ` + txid + `, ` + id + `)`
}

// ensureCursorsSQL gives a sink its start positions ($1 stream, $2 sink
// names, $3 FromBeginning). FromBeginning (the ELITEA_AUDIT_EXPORT_*_FROM
// variables) applies to operator sinks only: an administrator or project
// sink always starts at the head, and its history comes only through an
// audited backfill (RequestBackfill, E4.1b).
//
// Every stream has a row with the empty partition_key per sink. On a stream of one position it is the
// position. On a partitioned stream it is the sink's start on the stream and
// is never served or advanced: a partition that appears later starts there,
// so its rows written after the sink started are delivered and older ones
// stay history (E11.2b, issue 2711). A partitioned stream never names a
// partition with the empty key.
//
// Without FromBeginning a new sink starts at the newest row this statement
// can see (per partition, and the newest of all for the empty-key row), or at the
// snapshot's xmin when that is later. xmin alone is not enough: any
// transaction open elsewhere in the cluster holds it below rows that are
// already committed, and those rows would then be replayed as new. A row
// still in flight at this instant whose transaction is older than the newest
// visible row counts as history and is not exported.
func ensureCursorsSQL(heads string) string {
	return `
WITH bound AS (
    SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint AS xmin
), heads AS (
    ` + heads + `
), parts AS (
    SELECT h.partition_key, h.export_txid, h.id FROM heads AS h WHERE h.partition_key <> ''
    UNION ALL
    SELECT '', n.export_txid, n.id
      FROM (SELECT 1) AS one
      LEFT JOIN (SELECT export_txid, id FROM heads ORDER BY export_txid DESC, id DESC LIMIT 1) AS n ON true
), start AS (
    SELECT p.partition_key,
           CASE WHEN p.export_txid >= b.xmin THEN p.export_txid ELSE b.xmin END AS txid,
           CASE WHEN p.export_txid >= b.xmin THEN p.id ELSE 0 END AS id
      FROM parts AS p CROSS JOIN bound AS b
), wanted AS MATERIALIZED (
    SELECT k.id AS sink_id, st.partition_key,
           CASE WHEN $3::boolean AND k.origin = 'operator' THEN 0::bigint WHEN mark.sink_id IS NOT NULL THEN mark.last_txid ELSE st.txid END AS txid,
           CASE WHEN $3::boolean AND k.origin = 'operator' THEN 0::bigint WHEN mark.sink_id IS NOT NULL THEN mark.last_id ELSE st.id END AS id
      FROM elitea_runtime.audit_export_sinks AS k
     CROSS JOIN start AS st
      LEFT JOIN elitea_runtime.audit_export_cursors AS mark
             ON mark.stream = $1::text AND mark.sink_id = k.id AND mark.partition_key = ''
     WHERE k.name = ANY($2::text[])
       -- A project sink holds positions on its own project's partition only
       -- (E4.13a): never the platform partition "0" or another project's.
       AND (k.origin <> 'project' OR st.partition_key = '' OR st.partition_key = k.project_id::text)
       AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_cursors AS c
                        WHERE c.stream = $1::text AND c.sink_id = k.id AND c.partition_key = st.partition_key)
)
SELECT 1 FROM wanted AS w
 WHERE ` + positionStartSQL("$1::text", "w.sink_id", "w.partition_key", "w.txid", "w.id")
}

// pruneSinksSQL retires the records of operator sinks no longer configured
// ($1 the configured names, $2 the "decode" label, which is never retired),
// so a removed sink does not hold the retention sweep back forever. A record
// no dead letter names is deleted, and its cursors with it (ON DELETE
// CASCADE). A record that dead letters name is kept, disabled, with its
// cursors deleted: the dead letters are operator evidence and keep naming a
// sink record. Once dead-letter retention or a deletion (E11.3, #2483)
// removed the last dead letter that names it, the next prune deletes the
// record. It returns the rows deleted, disabled and the cursors released.
const pruneSinksSQL = `
WITH gone AS (
    SELECT k.id,
           EXISTS (SELECT 1 FROM elitea_runtime.audit_export_dead_letters d WHERE d.sink = k.name) AS named
      FROM elitea_runtime.audit_export_sinks k
     WHERE k.origin = 'operator' AND k.name <> $2 AND NOT (k.name = ANY($1::text[]))
), deleted AS (
    DELETE FROM elitea_runtime.audit_export_sinks k USING gone g
     WHERE k.id = g.id AND NOT g.named
    RETURNING k.id
), disabled AS (
    UPDATE elitea_runtime.audit_export_sinks k SET enabled = false, updated_at = clock_timestamp()
      FROM gone g
     WHERE k.id = g.id AND g.named AND k.enabled
    RETURNING k.id
), released AS (
    DELETE FROM elitea_runtime.audit_export_cursors c USING gone g
     WHERE c.sink_id = g.id AND g.named
    RETURNING 1
)
SELECT (SELECT count(*) FROM deleted), (SELECT count(*) FROM disabled), (SELECT count(*) FROM released)`

// sinkPartitionsSQL lists a sink's partitions on a stream, in a stable
// order ($1 stream, $2 sink name).
const sinkPartitionsSQL = `
SELECT c.partition_key
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = $1 AND k.name = $2 AND ` + ownPartitionSQL + `
 ORDER BY c.partition_key`

// readPositionSQL reads one partition's position, its last chain values and
// last chain link (E4.15a), the sink record it belongs to and the sink's
// delivery_seq counter ($1 stream, $2 sink name, $3 partition). A sink name
// is unique across origins (0305), so the record is found by name whatever
// its origin.
//
// It also reads the sink's filter (shared 0378, E4.1b), so a changed filter
// applies from the next batch, and the HEC acknowledgement state of the
// position (shared 0385, E4.7) with when the newest batch another position
// of the sink holds was sent.
const readPositionSQL = `
SELECT c.sink_id::text, c.last_txid, c.last_id, k.delivery_seq_next, c.last_chain_sequence, c.last_chain_hash, c.last_link_id,
       ` + sinkFilterColumns + `, ` + sinkScopeColumns + `,
       c.ack_state, ` + ackHeldElsewhereSQL + `
  FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = $1 AND k.name = $2 AND c.partition_key = $3 AND ` + ownPartitionSQL

const auditColumns = `e.id, e.timestamp, e.user_id, e.user_email, e.project_id, e.event_type, e.action,
       e.http_method, e.http_route, e.status_code, e.duration_ms, e.is_error,
       e.entity_type, e.entity_id, e.entity_name, e.trace_id, e.span_id, e.parent_span_id,
       c.partition_key, c.partition_seq, c.prev_hash, c.hash,
       e.acting_roles, e.elevation_id::text, e.credential_kind, e.central_override,
       e.reason_code, e.reason_missing, e.elevation_flagged, e.actor_label`

// selectLegacyRowsSQL reads rows inserted before 0196 (export_txid 0). That
// set is closed: the migration's lock waited for every inserting transaction.
const selectLegacyRowsSQL = `
SELECT e.export_txid, ` + auditColumns + `
  FROM centry.audit_events e
  LEFT JOIN elitea_runtime.audit_events_chain c ON c.audit_id = e.id
 WHERE e.export_txid = 0 AND e.id > $1
 ORDER BY e.id
 LIMIT $2`

// selectRowsSQL reads rows after a position whose inserting transaction has
// ended: it is below the oldest transaction still running when this
// statement's snapshot was taken.
const selectRowsSQL = `
SELECT e.export_txid, ` + auditColumns + `
  FROM centry.audit_events e
  LEFT JOIN elitea_runtime.audit_events_chain c ON c.audit_id = e.id
 WHERE e.export_txid <> 0
   AND (e.export_txid, e.id) > ($1::bigint, $2::bigint)
   AND e.export_txid < pg_snapshot_xmin(pg_current_snapshot())::text::bigint
 ORDER BY e.export_txid, e.id
 LIMIT $3`

// sinkFilterColumns read a sink record's filter (alias k), in the order of
// StoredFilter: what scanFilter scans.
const sinkFilterColumns = `coalesce(k.filter_sources, '{}'), k.min_severity, coalesce(k.filter_categories, '{}'),
       coalesce(k.filter_projects, '{}'), coalesce(k.filter_types, '{}'), k.content_level`

// lockSinkCounterSQL locks the sink row and reads its counter ($1 sink id).
const lockSinkCounterSQL = `
SELECT delivery_seq_next FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid FOR UPDATE`

// advanceCursorSQL is the partition's compare-and-set: it moves the position
// and records the last delivery_seq delivered and the last chain values ($1
// stream, $2 sink id, $3 partition, $4 txid, $5 id, $6 delivery_seq, $7 old
// txid, $8 old id, $9 chain sequence, $10 chain hash: NULL keeps the old
// values, as after a row from before its chain; $11 the last chain link
// settled, E4.15a). $6 NULL keeps the partition's delivery_seq: a batch the
// sink's filter dropped whole moves the position and stamps nothing.
//
// The move goes through the owner function of shared 0391 (issue 3673): the
// app role has no UPDATE on the positions, and the function refuses a move
// backward or onto a row the export has not read. It selects one row when
// the compare-and-set matched, so RowsAffected reads as the UPDATE's did.
const advanceCursorSQL = `
SELECT 1 WHERE elitea_runtime.audit_export_position_advance(
    $1::text, $2::uuid, $3::text, $7::bigint, $8::bigint, $4::bigint, $5::bigint,
    $6::bigint, $9::bigint, $10::bytea, $11::bigint)`

// advanceCounterSQL moves the sink's counter to the last value settled.
const advanceCounterSQL = `
UPDATE elitea_runtime.audit_export_sinks
   SET delivery_seq_next = $2, updated_at = clock_timestamp()
 WHERE id = $1::uuid`

// errSeqMoved reports that the sink's delivery_seq counter moved between the
// read and the record: the batch is read and sent again with new values.
var errSeqMoved = errors.New("audit export delivery_seq counter moved")

// maxSeqAttempts bounds how often one batch is re-sent because the counter
// moved under it, before the partition waits for the next pass.
const maxSeqAttempts = 3

// Drain relays every sink until its batch comes back short or fails. It
// returns the number of events settled, summed over the sinks. A failing sink
// does not stop the others.
func (r *AuditEventsRelay) Drain(ctx context.Context) (int, error) {
	if !r.pass.TryLock() {
		return 0, nil // a pass of this relay is already running
	}
	defer r.pass.Unlock()
	ok, err := r.holdLock(ctx)
	if err != nil || !ok {
		return 0, err
	}
	all, err := r.passSinks(ctx)
	if err != nil {
		return 0, err
	}
	names := sinkNames(all)
	if r.cfg.Provider == nil {
		types := make([]string, len(names))
		for i, name := range names {
			types[i] = sinkType(name)
		}
		if _, err := r.db.Exec(ctx, ensureSinksSQL, names, types, true); err != nil {
			return 0, fmt.Errorf("audit events export: ensure sink records: %w", err)
		}
	}
	configured := names
	sinks, names, err := r.switchedOn(ctx, all, names)
	if err != nil {
		return 0, err
	}
	ensure := ensureCursorsSQL(r.spec.headsSQL())
	if r.spec.chainOrdered {
		ensure = ensureChainCursorsSQL
		if _, err := r.db.Exec(ctx, dropGonePartitionsSQL, r.spec.stream); err != nil {
			return 0, fmt.Errorf("audit events export: drop the positions of deleted partitions: %w", err)
		}
	}
	if _, err := r.db.Exec(ctx, ensure, r.spec.stream, names, r.cfg.FromBeginning); err != nil {
		if sinkWentAway(err) {
			// A sink was deleted after this pass read the set: the next
			// pass reads it again.
			r.cfg.Logger.Debug("auditexport: a sink was deleted during the pass; the next pass reads the sink set again", "stream", r.spec.stream)
			return 0, nil
		}
		return 0, fmt.Errorf("audit events export: ensure cursors: %w", err)
	}
	if r.cfg.Provider == nil {
		// A fixed set retires what it does not name; a provider's records
		// are kept by the provider (SinkSet's operator sync).
		deleted, disabled, released, err := r.pruneSinks(ctx, configured)
		if err != nil {
			return 0, fmt.Errorf("audit events export: prune sink records: %w", err)
		}
		if deleted+disabled+released > 0 {
			r.cfg.Logger.Info("auditexport: retired the records of sinks no longer configured",
				"deleted", deleted, "disabled_with_dead_letters", disabled, "positions_released", released)
		}
	}
	total := 0
	var errs []error
	for _, sink := range sinks {
		// Re-driven dead letters go first (E4.16).
		if _, err := r.redriveSink(ctx, sink); err != nil && !sinkBusy(err) && !sinkWentAway(err) {
			errs = append(errs, fmt.Errorf("sink %s: re-drive: %w", sink.Name(), err))
		}
		n, err := r.drainSink(ctx, sink)
		total += n
		if err != nil && !sinkWentAway(err) {
			errs = append(errs, fmt.Errorf("sink %s: %w", sink.Name(), err))
		}
	}
	return total, errors.Join(errs...)
}

// switchedOn returns the sinks this pass serves and their names: every
// configured sink, or on the signal stream those whose signal switch is on.
// On a sink's transition to off (the first pass that sees it off, or off
// after on) it deletes the sink's stream positions and logs the off notice;
// a sink that stays off gets neither again, since nothing recreates its
// positions while it is off.
func (r *AuditEventsRelay) switchedOn(ctx context.Context, all []Sink, names []string) ([]Sink, []string, error) {
	if r.gate == nil {
		return all, names, nil
	}
	off, err := r.gate.sinksOff(ctx, r.db, names)
	if err != nil {
		return nil, nil, fmt.Errorf("audit events export: %w", err)
	}
	turnedOff := make([]string, 0, len(off))
	reasons := map[string]SignalSwitchReason{}
	sinks := make([]Sink, 0, len(all))
	onNames := make([]string, 0, len(names))
	for _, sink := range all {
		name := sink.Name()
		why, isOff := off[name]
		if r.gate.observe(name, why, isOff) {
			turnedOff, reasons[name] = append(turnedOff, name), why
		}
		if !isOff {
			sinks, onNames = append(sinks, sink), append(onNames, name)
		}
	}
	if len(turnedOff) == 0 {
		return sinks, onNames, nil
	}
	if _, err := r.db.Exec(ctx, releaseSignalPositionsSQL, r.spec.stream, turnedOff); err != nil {
		// Forget the transitions, so the next pass deletes and notices again.
		r.gate.forget(turnedOff)
		return nil, nil, fmt.Errorf("audit events export: release the positions of sinks with signals off: %w", err)
	}
	for _, name := range turnedOff {
		why := reasons[name]
		r.cfg.Logger.Warn("auditexport: security signals are off for this sink",
			"sink", name, "signals", "off", "reason", string(why),
			"why", signalSwitchHelp(why), "turn_on_with", SignalsSettingName)
	}
	return sinks, onNames, nil
}

// drainSink serves the sink's partitions round robin: one batch each per
// round, until every partition came back short or failed. A failing
// partition stops for the rest of the pass; the others keep moving.
func (r *AuditEventsRelay) drainSink(ctx context.Context, sink Sink) (int, error) {
	rows, err := r.db.Query(ctx, sinkPartitionsSQL, r.spec.stream, sink.Name())
	if err != nil {
		return 0, fmt.Errorf("list partitions: %w", err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("list partitions: %w", err)
	}
	active := listed[:0]
	for _, partition := range listed {
		// The empty-key row of a partitioned stream is the sink's start, not a
		// partition (ensureCursorsSQL).
		if !r.spec.partitioned || partition != "" {
			active = append(active, partition)
		}
	}
	total := 0
	var errs []error
	for len(active) > 0 && ctx.Err() == nil {
		var next []string
		for _, partition := range active {
			if ctx.Err() != nil {
				break
			}
			n, full, err := r.exportPartitionBatch(ctx, sink, partition)
			total += n
			if sinkBusy(err) {
				// Another pass holds the sink (the lock is the sink's, not
				// the partition's): the sink goes on next tick, from the
				// positions it has.
				r.cfg.Logger.Debug("auditexport: sink busy; it goes on next pass",
					"stream", r.spec.stream, "sink", sink.Name())
				return total, errors.Join(errs...)
			}
			if err != nil {
				if r.spec.partitioned {
					err = fmt.Errorf("partition %q: %w", partition, err)
				}
				errs = append(errs, err)
				continue
			}
			if full {
				next = append(next, partition)
			}
		}
		active = next
	}
	return total, errors.Join(errs...)
}

// pruneSinks runs pruneSinksSQL in a transaction that holds the sink-records
// lock exclusively, so no dead letter is written between its check and its
// delete (see sinkRecordsLockKey). The statement starts after the lock is
// granted, so its snapshot sees every dead letter committed before.
func (r *AuditEventsRelay) pruneSinks(ctx context.Context, names []string) (deleted, disabled, released int64, err error) {
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, sinkRecordsLockKey); err != nil {
		return 0, 0, 0, err
	}
	if err := tx.QueryRow(ctx, pruneSinksSQL, names, DecodeSinkName).Scan(&deleted, &disabled, &released); err != nil {
		return 0, 0, 0, err
	}
	return deleted, disabled, released, tx.Commit(ctx)
}

// exportPartitionBatch sends one batch of one partition to one sink from
// its own position, stamped with the sink's next delivery_seq values. full
// reports a whole batch was read and settled, so more may follow.
//
// The sink lock (sinkLockKey) is held across the stamp, the send and the
// record, so the relays of the other streams, in this process or on another
// replica, wait instead of invalidating each other's sends: the streams share
// the sink's one counter. The compare-and-set on the counter stays as the
// guard for the case the lock cannot cover, a lock session lost mid-send.
func (r *AuditEventsRelay) exportPartitionBatch(ctx context.Context, sink Sink, partition string) (int, bool, error) {
	unlock, err := r.lockSink(ctx, sink.Name())
	if err != nil {
		return 0, false, err
	}
	defer unlock()
	for attempt := 1; ; attempt++ {
		n, full, err := r.sendPartitionBatch(ctx, sink, partition)
		if !errors.Is(err, errSeqMoved) {
			return n, full, err
		}
		if attempt >= maxSeqAttempts {
			return 0, false, fmt.Errorf("batch re-sent %d times: %w", attempt, err)
		}
		r.cfg.Logger.Debug("auditexport: delivery_seq counter moved during a send; re-sending the batch with new values",
			"stream", r.spec.stream, "sink", sink.Name(), "partition", partition)
	}
}

// sinkLockKey is the session advisory lock that serialises the batches of
// one sink across streams and replicas.
func sinkLockKey(sink string) int64 { return lockKey("sink:" + sink) }

// sendPartitionBatch is one attempt of exportPartitionBatch. The chain links
// the position has not settled (re-anchors, E4.15a) go first, ahead of the
// batch's events, stamped from the same counter; a position with links and
// no new event sends the links alone. The count returned is of events, not
// links.
//
// The sink's filter (E4.1b) applies after the chain check and before the
// stamp: an event the filter drops takes no delivery_seq, and the position
// moves past it with the next settled event, or alone when the batch held
// nothing the filter admits. The sequence is therefore gap-free over what
// the sink was meant to receive.
func (r *AuditEventsRelay) sendPartitionBatch(ctx context.Context, sink Sink, partition string) (int, bool, error) {
	var (
		sinkID    string
		from      position
		seq       int64
		chainSeq  *int64
		chainHash []byte
		lastLink  int64
		stored    StoredFilter
		scope     SinkScope
		ackState  []byte
		ackHeld   *time.Time
	)
	if err := r.db.QueryRow(ctx, readPositionSQL, r.spec.stream, sink.Name(), partition).Scan(&sinkID, &from.txid, &from.id, &seq, &chainSeq, &chainHash, &lastLink,
		&stored.Sources, &stored.MinSeverity, &stored.Categories, &stored.Projects, &stored.Types, &stored.ContentLevel,
		&scope.Origin, &scope.ProjectID, &ackState, &ackHeld); err != nil {
		return 0, false, fmt.Errorf("read position: %w", err)
	}
	read, readAt, err := r.readAfter(ctx, from, partition)
	if err != nil {
		return 0, false, err
	}
	var (
		links     []chainLink
		linkEvent []Event
	)
	if r.chain != nil {
		// A project sink's position on a partitioned stream is its own
		// partition (ownPartitionSQL), whose links are its own.
		var project int64
		if !r.spec.partitioned {
			project = scope.Project()
		}
		if links, linkEvent, err = readLinks(ctx, r.db, r.spec.stream, linkPartition(r.spec.stream, r.spec.partitioned, partition), lastLink, project); err != nil {
			return 0, false, err
		}
		withProjectTenant(linkEvent, scope.Project())
	}
	if len(read) == 0 && len(links) == 0 {
		return 0, false, nil
	}
	if len(read) > 0 {
		if err := r.checkChain(ctx, read, readAt, partition, from, chainSeq, chainHash); err != nil {
			return 0, false, err
		}
	}
	full := len(read) == r.cfg.BatchSize
	// A project sink's filter is forced to its project here, on every
	// batch, whatever its stored filter says (E4.13a).
	events, upTo := admitted(ScopedFilter(stored, scope), read)
	if len(events) == 0 && len(links) == 0 {
		// Nothing for this sink: move past the batch, stamping nothing.
		if err := r.record(ctx, sinkID, partition, from, readAt[len(readAt)-1], seq, seq, r.lastChain(read), lastLink); err != nil {
			return 0, false, err
		}
		return 0, full, nil
	}
	if r.gate != nil {
		// The signal stream: the sink's content level (E7.1a) applies to
		// the admitted events, after the filter and before the stamp.
		if err := r.applyContentLevel(ctx, stored.ContentLevel, scope, events); err != nil {
			return 0, false, err
		}
	}
	batch := append(linkEvent, events...)
	// at[i] is where the position stands once batch[i] is settled: a link
	// moves no position; an admitted event moves it to just before the next
	// admitted event, past every event the filter dropped in between.
	at := make([]position, 0, len(batch))
	lastOf := make([]int, 0, len(batch))
	for range links {
		at = append(at, from)
		lastOf = append(lastOf, -1)
	}
	for _, i := range upTo {
		at = append(at, readAt[i])
		lastOf = append(lastOf, i)
	}
	for i := range batch {
		v := seq + int64(i) + 1
		batch[i].DeliverySeq = &v
	}
	sendCtx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	sendCtx = withAckSlot(sendCtx, r.ackSlot(sinkID, partition, from, ackState, ackHeld))
	sendErr := sink.Send(sendCtx, batch)
	cancel()
	if isHeld(sendErr) {
		// Held, not failed (an indexer acknowledgement, or the sink's
		// back-off after a failure, E4.16): the position is served again
		// next pass.
		sendErr = withSettled(settledCount(sendErr, len(batch)), errAckHeld)
	}
	settled := settledCount(sendErr, len(batch))
	settledEvents := max(0, settled-len(links))
	if settled > 0 {
		to := at[settled-1]
		linkID := lastLink
		for i := 0; i < min(settled, len(links)); i++ {
			linkID = links[i].id
		}
		chain := lastChainValues{}
		if last := lastOf[settled-1]; last >= 0 {
			chain = r.lastChain(read[:last+1])
		}
		if err := r.record(ctx, sinkID, partition, from, to, seq, seq+int64(settled), chain, linkID); err != nil {
			if errors.Is(err, errSeqMoved) {
				return 0, false, err
			}
			if errors.Is(err, ErrCursorMoved) {
				return settledEvents, false, errors.Join(sendErr, err)
			}
			return 0, false, errors.Join(sendErr, fmt.Errorf("record delivery: %w", err))
		}
	}
	if errors.Is(sendErr, errAckHeld) {
		return settledEvents, false, nil
	}
	if sendErr != nil {
		return settledEvents, false, sendErr
	}
	return settledEvents, full, nil
}

// errAckHeld stands for ErrAwaitingAck once the relay saw it.
var errAckHeld = errors.New("held for the indexer acknowledgement")

// ackHeldElsewhereSQL is when the newest HEC acknowledgement state another
// position of the sink (alias c) holds was sent (NULL: none): its batch
// took delivery_seq values from the sink's one counter and is not recorded
// yet, so no other batch of the sink may be stamped until it is or its
// ack_timeout passes (E4.7, ackSlot.others).
const ackHeldElsewhereSQL = `(
    SELECT max((o.ack_state->>'sent_at')::timestamptz) FROM elitea_runtime.audit_export_cursors o
     WHERE o.sink_id = c.sink_id AND o.ack_state IS NOT NULL
       AND (o.stream, o.partition_key) <> (c.stream, c.partition_key))`

// saveAckStateSQL stores a position's HEC acknowledgement state, guarded by
// the position it was read at ($1 stream, $2 sink id, $3 partition, $4
// txid, $5 id, $6 state).
// The owner function of shared 0391 writes it (issue 3673); one row is
// selected when the position still matched.
const saveAckStateSQL = `
SELECT 1 WHERE elitea_runtime.audit_export_position_ack_state(
    $1::text, $2::uuid, $3::text, $4::bigint, $5::bigint, $6::jsonb)`

// ackSlot is the persisted HEC acknowledgement state of a position. Each
// save is one statement: no transaction is held while the sink polls.
// othersSentAt is when the newest batch another position of the sink holds
// was sent, read with the position.
func (r *AuditEventsRelay) ackSlot(sinkID, partition string, at position, state []byte, othersSentAt *time.Time) *ackSlot {
	others := func(context.Context) (time.Time, error) {
		if othersSentAt == nil {
			return time.Time{}, nil
		}
		return *othersSentAt, nil
	}
	return &ackSlot{state: state, others: others, save: func(ctx context.Context, state []byte) error {
		tag, err := r.db.Exec(ctx, saveAckStateSQL, r.spec.stream, sinkID, partition, at.txid, at.id, state)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrCursorMoved
		}
		return nil
	}}
}

// admitted keeps the events of a read batch that f admits, in order, and
// for each the index in read up to which settling it covers: the event
// before the next admitted one, the last of the batch for the last.
func admitted(f Filter, read []Event) ([]Event, []int) {
	var (
		keep []Event
		upTo []int
	)
	for i, e := range read {
		if !f.Admits(e) {
			continue
		}
		if n := len(upTo); n > 0 {
			upTo[n-1] = i - 1
		}
		keep = append(keep, e)
		upTo = append(upTo, i)
	}
	if n := len(upTo); n > 0 {
		upTo[n-1] = len(read) - 1
	}
	return keep, upTo
}

// record moves a partition's position from from to to and the sink's
// counter from seq to last, in one transaction that locks the sink row. It
// returns errSeqMoved when the counter is no longer seq and ErrCursorMoved
// when the position is no longer from; either way nothing is recorded.
func (r *AuditEventsRelay) record(ctx context.Context, sinkID, partition string, from, to position, seq, last int64, chain lastChainValues, linkID int64) error {
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var current int64
	if err := tx.QueryRow(ctx, lockSinkCounterSQL, sinkID).Scan(&current); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCursorMoved // the sink record was deleted: its cursors went with it
		}
		return err
	}
	if current != seq {
		return errSeqMoved
	}
	var stamped *int64
	if last != seq {
		stamped = &last
	}
	tag, err := tx.Exec(ctx, advanceCursorSQL, r.spec.stream, sinkID, partition, to.txid, to.id, stamped, from.txid, from.id, chain.seq, chain.hash, linkID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrCursorMoved
	}
	if _, err := tx.Exec(ctx, advanceCounterSQL, sinkID, last); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readAfter reads the next batch of a partition after a position: rows from
// before export_txid existed first (centry.audit_events before 0196), then
// rows whose inserting transaction has ended.
func (r *AuditEventsRelay) readAfter(ctx context.Context, from position, partition string) ([]Event, []position, error) {
	if from.txid == 0 && r.spec.legacySQL != "" {
		rows, err := r.db.Query(ctx, r.spec.legacySQL, from.id, r.cfg.BatchSize)
		if err != nil {
			return nil, nil, fmt.Errorf("read rows: %w", err)
		}
		events, positions, err := r.spec.scan(rows)
		if err != nil || len(events) > 0 {
			return r.prepared(ctx, events, positions, err)
		}
	}
	args := []any{from.txid, from.id, r.cfg.BatchSize}
	if r.spec.partitioned {
		args = append(args, partition)
	}
	scan := r.spec.scan
	if r.spec.scanWith != nil {
		var err error
		if scan, err = r.spec.scanWith(ctx, r.db); err != nil {
			return nil, nil, err
		}
	}
	rows, err := r.db.Query(ctx, r.spec.rowsSQL, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("read rows: %w", err)
	}
	events, positions, err := scan(rows)
	return r.prepared(ctx, events, positions, err)
}

// prepared completes a scanned batch with the stream's prepare step, on the
// legacy rows and the ordered rows alike.
func (r *AuditEventsRelay) prepared(
	ctx context.Context, events []Event, positions []position, err error,
) ([]Event, []position, error) {
	if err != nil || len(events) == 0 || r.spec.prepare == nil {
		return events, positions, err
	}
	if err := r.spec.prepare(ctx, r.db, events); err != nil {
		return nil, nil, err
	}
	return events, positions, nil
}

func scanAuditRows(rows pgx.Rows) ([]Event, []position, error) {
	defer rows.Close()
	var (
		events    []Event
		positions []position
	)
	for rows.Next() {
		var (
			txid                                             int64
			row                                              AuditRow
			userID, projectID                                *int32
			entityID                                         *int64
			statusCode                                       *int16
			userEmail, method, route, entityType, entityName *string
			actorLabel                                       *string
			traceID, spanID, parentSpanID                    *string
			elevationID, credentialKind, reasonCode          *string
			actingRoles                                      []string
		)
		if err := rows.Scan(&txid, &row.ID, &row.Timestamp, &userID, &userEmail, &projectID, &row.EventType, &row.Action,
			&method, &route, &statusCode, &row.DurationMS, &row.IsError,
			&entityType, &entityID, &entityName, &traceID, &spanID, &parentSpanID,
			&row.PartitionKey, &row.PartitionSeq, &row.PrevHash, &row.Hash,
			&actingRoles, &elevationID, &credentialKind, &row.CentralOverride,
			&reasonCode, &row.ReasonMissing, &row.ElevationFlagged, &actorLabel); err != nil {
			return nil, nil, err
		}
		if actingRoles != nil {
			row.ActingRoles = &actingRoles
		}
		row.ElevationID, row.CredentialKind, row.ReasonCode = deref(elevationID), deref(credentialKind), deref(reasonCode)
		row.UserID, row.ProjectID, row.EntityID = widen(userID), widen(projectID), entityID
		row.ActorLabel = deref(actorLabel)
		if statusCode != nil {
			v := int32(*statusCode)
			row.StatusCode = &v
		}
		row.UserEmail, row.HTTPMethod, row.HTTPRoute = deref(userEmail), deref(method), deref(route)
		row.EntityType, row.EntityName = deref(entityType), deref(entityName)
		row.TraceID, row.SpanID, row.ParentSpanID = deref(traceID), deref(spanID), deref(parentSpanID)
		events = append(events, FromAuditRow(row))
		positions = append(positions, position{txid: txid, id: row.ID})
	}
	return events, positions, rows.Err()
}

func widen(v *int32) *int64 {
	if v == nil {
		return nil
	}
	w := int64(*v)
	return &w
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func lockKey(stream string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("elitea-platform:auditexport:" + stream))
	return int64(h.Sum64()) // PostgreSQL advisory locks use the bit pattern.
}

// DeadLetterRecorder stores dead letters in
// elitea_runtime.audit_export_dead_letters.
type DeadLetterRecorder struct{ DB DB }

const insertDeadLetterSQL = `
INSERT INTO elitea_runtime.audit_export_dead_letters
    (source_ref, event_id, sink, reason, attempts, event, stream, project_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (source_ref, sink) DO UPDATE
   SET attempts = EXCLUDED.attempts, reason = EXCLUDED.reason, event = EXCLUDED.event,
       stream = EXCLUDED.stream, project_id = EXCLUDED.project_id, dead_lettered_at = clock_timestamp()`

// ensureDeadLetterSinkSQL gives a dead letter's sink a record when it has
// none ($1 name, $2 type, $3 enabled). Insert-only: a record the prune
// disabled stays disabled; only a relay pass that has the sink configured
// enables it again (ensureSinksSQL).
const ensureDeadLetterSinkSQL = `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled, seeded_fresh)
VALUES ($1, $2, 'operator', $3,
        coalesce((SELECT fresh FROM elitea_runtime.audit_export_install), false))
ON CONFLICT (name) DO NOTHING`

// Streams are the relay streams that export events and so can dead-letter
// them. Each has a row in elitea_runtime.audit_export_dead_letter_classes
// (shared 0310): the retention class its dead letters follow
// (TestEveryRelayStreamHasADeadLetterClass). A stream added here needs its
// row in a new migration.
var Streams = []string{StreamAdminAudit, StreamRunSteps, StreamSecurityAudit, StreamSecuritySignals}

// sourceStreams maps an envelope source to the relay stream that carries it.
var sourceStreams = map[Source]string{
	SourceAdminAudit:     StreamAdminAudit,
	SourceRunStep:        StreamRunSteps,
	SourceSecurityAudit:  StreamSecurityAudit,
	SourceSecuritySignal: StreamSecuritySignals,
}

// StreamOf is the relay stream of an event's source, the stream column of
// its dead letter. A source no stream carries yet keeps its own name, which
// has no retention class until its stream adds one.
func StreamOf(source Source) string {
	if stream, ok := sourceStreams[source]; ok {
		return stream
	}
	return string(source)
}

// deadLetterProject is the project column of a dead letter: the tenant
// project, or nil for a platform event (none, or 0).
func deadLetterProject(e Event) *int64 {
	if e.Tenant.ProjectID == nil || *e.Tenant.ProjectID <= 0 {
		return nil
	}
	return e.Tenant.ProjectID
}

// sinkRecordsLockKey serialises the prune of sink records against dead-letter
// inserts: the recorder holds it shared for its ensure and insert, the prune
// exclusively for its check and delete. Without it a dead letter written
// between the prune's "does a dead letter name this sink" and its delete
// would name a record that no longer exists.
var sinkRecordsLockKey = lockKey("sink_records")

// RecordDeadLetters implements DeadLetterStore. In one transaction it first
// makes sure the sink has a record, so every dead letter names one: the
// security audit relay can dead-letter before any table relay ran, and
// "decode" is a label with no relay at all (its record is disabled and
// internal).
func (d DeadLetterRecorder) RecordDeadLetters(ctx context.Context, sink string, events []Event, reason string, attempts int) error {
	if len(events) == 0 {
		return nil
	}
	conn, err := d.DB.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("dead letters: acquire: %w", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("dead letters: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, sinkRecordsLockKey); err != nil {
		return fmt.Errorf("dead letters: lock sink records: %w", err)
	}
	if _, err := tx.Exec(ctx, ensureDeadLetterSinkSQL, sink, sinkType(sink), sink != DecodeSinkName); err != nil {
		return fmt.Errorf("ensure sink record: %w", err)
	}
	// A dead letter never holds an excerpt (ADR-0058 E7.2c): the table has
	// no content class.
	for _, e := range stripExcerpts(events) {
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, insertDeadLetterSQL, e.Ref(), e.EventID, sink, reason, attempts, string(raw),
			StreamOf(e.Source), deadLetterProject(e)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Monitor reports each stream's backlog and lag.
type Monitor struct {
	DB      DB
	Metrics *Metrics
	Logger  *slog.Logger
	// Interval defaults to 15s.
	Interval time.Duration
	// Security reports the security audit stream too. elitea-main sets it
	// on every install: the relay runs whatever the governance flag (#1499).
	Security bool
}

const securityBacklogSQL = `
SELECT count(*), coalesce(extract(epoch FROM clock_timestamp() - min(created_at)), 0)::float8
  FROM elitea_runtime.security_audit_outbox
 WHERE exported_at IS NULL`

// slowestPositionSQL is the position of the sink furthest behind. No row
// means the relay has not made its positions yet, and nothing is counted, so
// the first scrape never counts the whole table.
const slowestPositionSQL = `
SELECT last_txid, last_id FROM elitea_runtime.audit_export_cursors
 WHERE stream = $1 ORDER BY last_txid, last_id LIMIT 1`

// The backlog is counted in two statements so each uses an index: rows after
// the position (the partial export-order index), and rows from before 0196
// (the primary key), which only count while the position is still among them.
const auditBacklogSQL = `
SELECT count(*), min(e.timestamp)
  FROM centry.audit_events e
 WHERE e.export_txid <> 0 AND (e.export_txid, e.id) > ($1::bigint, $2::bigint)`

const auditLegacyBacklogSQL = `
SELECT count(*), min(e.timestamp)
  FROM centry.audit_events e
 WHERE e.export_txid = 0 AND e.id > $1`

// Observe reads both streams once.
func (m Monitor) Observe(ctx context.Context) error {
	var errs []error
	if m.Security {
		var n int64
		var lag float64
		if err := m.DB.QueryRow(ctx, securityBacklogSQL).Scan(&n, &lag); err != nil {
			errs = append(errs, fmt.Errorf("security audit backlog: %w", err))
		} else {
			m.Metrics.SetStream(StreamSecurityAudit, n, lag)
		}
	}
	if n, lag, err := m.auditBacklog(ctx); err != nil {
		errs = append(errs, fmt.Errorf("audit events backlog: %w", err))
	} else {
		m.Metrics.SetStream(StreamAdminAudit, n, lag)
	}
	if n, lag, err := m.runStepsBacklog(ctx); err != nil {
		errs = append(errs, fmt.Errorf("run steps backlog: %w", err))
	} else {
		m.Metrics.SetStream(StreamRunSteps, n, lag)
	}
	return errors.Join(errs...)
}

func (m Monitor) auditBacklog(ctx context.Context) (int64, float64, error) {
	var at position
	err := m.DB.QueryRow(ctx, slowestPositionSQL, StreamAdminAudit).Scan(&at.txid, &at.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	var (
		total  int64
		oldest *time.Time
	)
	count := func(sql string, args ...any) error {
		var n int64
		var first *time.Time
		if err := m.DB.QueryRow(ctx, sql, args...).Scan(&n, &first); err != nil {
			return err
		}
		total += n
		if first != nil && (oldest == nil || first.Before(*oldest)) {
			oldest = first
		}
		return nil
	}
	if at.txid == 0 {
		if err := count(auditLegacyBacklogSQL, at.id); err != nil {
			return 0, 0, err
		}
	}
	if err := count(auditBacklogSQL, at.txid, at.id); err != nil {
		return 0, 0, err
	}
	lag := 0.0
	if oldest != nil {
		lag = max(0, time.Since(*oldest).Seconds())
	}
	return total, lag, nil
}

const runStepsBacklogSQL = `
SELECT count(*), min(s.recorded_at)
  FROM elitea_runtime.run_steps s
 WHERE (s.export_txid, s.id) > ($1::bigint, $2::bigint)`

// runStepsBacklog counts the step records the slowest run_steps sink has
// not passed. No position yet means nothing is counted.
func (m Monitor) runStepsBacklog(ctx context.Context) (int64, float64, error) {
	var at position
	err := m.DB.QueryRow(ctx, slowestPositionSQL, StreamRunSteps).Scan(&at.txid, &at.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	var (
		n      int64
		oldest *time.Time
	)
	if err := m.DB.QueryRow(ctx, runStepsBacklogSQL, at.txid, at.id).Scan(&n, &oldest); err != nil {
		return 0, 0, err
	}
	lag := 0.0
	if oldest != nil {
		lag = max(0, time.Since(*oldest).Seconds())
	}
	return n, lag, nil
}

// Run observes until ctx ends.
func (m Monitor) Run(ctx context.Context) {
	interval := m.Interval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	logger := m.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		obsCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := m.Observe(obsCtx); err != nil && ctx.Err() == nil {
			logger.Warn("auditexport: backlog observation failed", "err", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
