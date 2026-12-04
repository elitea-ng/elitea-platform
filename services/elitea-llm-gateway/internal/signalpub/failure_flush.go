package signalpub

// The flush of the per-type count of signals never published to the
// database (ADR-0058 section 4, story E1.10c, issue 2651).
//
// For three gateway signal types there is no table row to reconcile from
// (content.provider_refusal, the edge identity refusals, the gateway's egress
// refusals): when one of them is not published, the counter is the only
// record. elitea-main has no per-replica view of the gateway's /metrics, so
// each replica writes its cumulative counts by type to
// gateway.security_signal_publish_failures (shared migration 0307), and
// elitea-main raises platform.signal_dropped from that table.
//
// What is counted: every signal of the type that was never published, for
// any reason: a publish the stream refused or that failed, signing off, and
// a signal dropped before it (a full buffer, a stop, a signal that failed its
// grammar). For the types with no backstop a drop is as lost as a failed
// publish.
//
// The flusher runs on its own goroutine on a timer and writes when a count
// changed since its last successful write, and at least every
// FailureRefreshInterval while the replica has a row, so that elitea-main,
// which deletes the rows of a replica not seen for a day, never deletes the
// row of a live replica (a new row would count from zero again). A database error is logged
// at most once a minute and the next tick writes the same counts again; no
// request ever waits for it: Publish never touches the flusher.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// FailureFlushInterval is the default flush period.
const FailureFlushInterval = 15 * time.Second

// FailureRefreshInterval is the longest a live replica leaves its rows
// unwritten, far below elitea-main's one-day stale bound.
const FailureRefreshInterval = time.Hour

// failureFlushTimeout bounds one write.
const failureFlushTimeout = 5 * time.Second

// Lost is the number of signals never published, by type: the dropped and
// the failed counts of every reason added up.
func (p *Publisher) Lost() map[string]int64 {
	out := map[string]int64{}
	if p == nil {
		return out
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, table := range []map[string]map[string]int64{p.dropped, p.failed} {
		for t, byReason := range table {
			for _, n := range byReason {
				out[t] += n
			}
		}
	}
	return out
}

// FailureStore writes one replica's cumulative counts by type. written is
// what the last successful write held: a row the store has to create again
// (elitea-main deleted it as stale, after observing it in full) starts its
// observation there, so the counts elitea-main already raised are not raised
// a second time.
type FailureStore interface {
	UpsertPublishFailures(ctx context.Context, replicaID string, counts, written map[string]int64, at time.Time) error
}

// FailureFlusherConfig builds a FailureFlusher.
type FailureFlusherConfig struct {
	Publisher *Publisher
	Store     FailureStore
	// ReplicaID names this process; NewReplicaID by default.
	ReplicaID string
	// Interval defaults to FailureFlushInterval.
	Interval time.Duration
	Logger   *slog.Logger
	// Now defaults to time.Now.
	Now func() time.Time
}

// FailureFlusher writes the publisher's lost counts on a timer.
type FailureFlusher struct {
	cfg       FailureFlusherConfig
	written   map[string]int64
	writtenAt time.Time
	lastLog   time.Time
}

// NewFailureFlusher builds a flusher; nil when there is no publisher or no
// store (no NATS, or no database).
func NewFailureFlusher(cfg FailureFlusherConfig) *FailureFlusher {
	if cfg.Publisher == nil || cfg.Store == nil {
		return nil
	}
	if cfg.ReplicaID == "" {
		cfg.ReplicaID = NewReplicaID()
	}
	if cfg.Interval <= 0 {
		cfg.Interval = FailureFlushInterval
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &FailureFlusher{cfg: cfg, written: map[string]int64{}}
}

// ReplicaID is the id this flusher writes under.
func (f *FailureFlusher) ReplicaID() string { return f.cfg.ReplicaID }

// Run flushes every interval until ctx ends, and once more then (with a
// fresh bounded context), so the counts of a stopping replica are written.
func (f *FailureFlusher) Run(ctx context.Context) {
	if f == nil {
		return
	}
	t := time.NewTicker(f.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), failureFlushTimeout)
			_ = f.Flush(final)
			cancel()
			return
		case <-t.C:
			_ = f.Flush(ctx)
		}
	}
}

// Flush writes the counts when one changed since the last successful write,
// or when the last write is FailureRefreshInterval old. On an error nothing
// is marked written, so the next call retries.
func (f *FailureFlusher) Flush(ctx context.Context) error {
	if f == nil {
		return nil
	}
	counts := f.cfg.Publisher.Lost()
	if len(counts) == 0 || (maps.Equal(counts, f.written) && f.cfg.Now().Sub(f.writtenAt) < FailureRefreshInterval) {
		return nil
	}
	wctx, cancel := context.WithTimeout(ctx, failureFlushTimeout)
	defer cancel()
	if err := f.cfg.Store.UpsertPublishFailures(wctx, f.cfg.ReplicaID, counts, f.written, f.cfg.Now().UTC()); err != nil {
		now := f.cfg.Now()
		if f.lastLog.IsZero() || now.Sub(f.lastLog) >= time.Minute {
			f.lastLog = now
			f.cfg.Logger.Warn("security signal publish failure counts not written; retrying on the next flush (one line a minute)", "err", err)
		}
		return err
	}
	f.written, f.writtenAt = counts, f.cfg.Now()
	return nil
}

// NewReplicaID is the host name (in Kubernetes the kubelet sets it to the
// pod name) and a random suffix minted per process, so a restart writes a
// new row. Without a host name it is "gateway" and the suffix; the id is
// held for the process lifetime by the flusher.
func NewReplicaID() string {
	return replicaID(os.Hostname)
}

func replicaID(hostname func() (string, error)) string {
	host, err := hostname()
	host = strings.TrimSpace(host)
	if err != nil || host == "" {
		host = "gateway"
	}
	if len(host) > 100 {
		host = host[:100]
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return host + "-" + hex.EncodeToString(b[:])
}

// PoolFailureStore writes gateway.security_signal_publish_failures.
type PoolFailureStore struct{ Pool *pgxpool.Pool }

// upsertFailureSQL writes one row per type, refreshing updated_at of an
// unchanged one. An existing row's observed_count and episode belong to
// elitea-main and are never touched. A new row starts its observation at
// the count of this replica's last successful write: 0 for a first write;
// for a row elitea-main deleted as stale, the count it had observed in full
// before deleting it (it deletes only fully observed rows).
const upsertFailureSQL = `INSERT INTO gateway.security_signal_publish_failures
	(replica_id, signal_type, failed_count, observed_count, updated_at)
SELECT $1, t.signal_type, t.failed_count, LEAST(t.observed_count, t.failed_count), $5
  FROM unnest($2::text[], $3::bigint[], $4::bigint[]) AS t(signal_type, failed_count, observed_count)
ON CONFLICT (replica_id, signal_type) DO UPDATE
   SET failed_count = EXCLUDED.failed_count, updated_at = EXCLUDED.updated_at`

// UpsertPublishFailures implements FailureStore.
func (s PoolFailureStore) UpsertPublishFailures(ctx context.Context, replicaID string, counts, written map[string]int64, at time.Time) error {
	if s.Pool == nil || len(counts) == 0 {
		return nil
	}
	types := make([]string, 0, len(counts))
	ns := make([]int64, 0, len(counts))
	seen := make([]int64, 0, len(counts))
	for t, n := range counts {
		types = append(types, t)
		ns = append(ns, n)
		seen = append(seen, written[t])
	}
	_, err := s.Pool.Exec(ctx, upsertFailureSQL, replicaID, types, ns, seen, at)
	return err
}
