package keys

// The missing-key behaviour and the Argo CD double sync (issue #2560)
// against a real PostgreSQL built from the ledgered migration corpus
// (dbtest template, one database per test). Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../infra/db/migrations/001_initial.sql"
)

var (
	template string
	dbSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		os.Exit(m.Run())
	}
	bootstrap, err := os.ReadFile(bootstrapSchema)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read bootstrap schema: %v\n", err)
		os.Exit(1)
	}
	ctx, cancel := dbtest.BuildContext(context.Background())
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open admin pool: %v\n", err)
		cancel()
		os.Exit(1)
	}
	name, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.Spec{Files: platformmigrations.Files, Seed: string(bootstrap)})
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build keys template: %v\n", err)
		os.Exit(1)
	}
	template = name
	os.Exit(m.Run())
}

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the security signal key integration tests", databaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_keys_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), dbSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		dropPool, err := pgxpool.New(dropCtx, databaseURL)
		if err != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

// fixtureSignal is one signal with no person: a system actor.
func fixtureSignal(at time.Time) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: at,
		Actor:       securitysignal.InputActor{Type: "system", ID: "scheduler"},
		Type:        "platform.inspection_disabled",
		Disposition: securitysignal.DispositionObserved,
	}
}

func ingest(t *testing.T, pool *pgxpool.Pool, ing *securitysignal.Ingester, in securitysignal.Input) error {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := ing.Ingest(ctx, tx, in); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type storedSignal struct {
	Type     string
	DedupKey string
	Count    int64
	Labels   []string
}

func stored(t *testing.T, pool *pgxpool.Pool, signalType string) []storedSignal {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT convert_from(canonical, 'UTF8') FROM elitea_runtime.security_signals WHERE signal_type = $1 ORDER BY id`, signalType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []storedSignal
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var c struct {
			Signal struct {
				Type     string   `json:"type"`
				DedupKey string   `json:"dedup_key"`
				Count    int64    `json:"count"`
				Labels   []string `json:"labels"`
			} `json:"signal"`
		}
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, storedSignal{c.Signal.Type, c.Signal.DedupKey, c.Signal.Count, c.Signal.Labels})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func rejectedWith(t *testing.T, reader *sdkmetric.ManualReader, reason string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != "elitea.security_signal.ingest" || !ok {
				continue
			}
			for _, p := range sum.DataPoints {
				r, _ := p.Attributes.Value("reason")
				res, _ := p.Attributes.Value("result")
				if r.AsString() == reason && res.AsString() == "rejected" {
					n += p.Value
				}
			}
		}
	}
	return n
}

// switchable is a key source an episode test can turn off again: the file
// loader keeps its last good key, so in one process a key goes missing only
// before it was first read.
type switchable struct {
	on  atomic.Bool
	set *Set
}

func (s *switchable) DigestKeys() ([]securitysignal.DigestKey, error) {
	if !s.on.Load() {
		return nil, ErrKeyMissing
	}
	return s.set.DigestKeys()
}

// With the HMAC key absent, signals are dropped and counted with the reason
// key_missing, and one platform.signal_dropped with the unkeyed marker is
// raised per episode, with the episode's count.
func TestHMACKeyAbsentDropsAndRaisesOncePerEpisode(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "hmac.json")
	c := &clock{t: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	set := Load(Config{Logger: discard(), Now: c.now, Lookup: env(map[string]string{HMACKeyFileEnv: path})})
	if e := entryOf(set, KindDeploymentHMAC); e.State != StateMissing {
		t.Fatalf("posture %+v", e)
	}
	reader := sdkmetric.NewManualReader()
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: set, Meter: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), Now: c.now,
	})

	for range 3 {
		err := ingest(t, pool, ing, fixtureSignal(c.now()))
		var re *securitysignal.RejectError
		if !errors.Is(err, securitysignal.ErrNoDigestKey) || !errors.As(err, &re) || re.Reason != securitysignal.ReasonKeyMissing {
			t.Fatalf("ingest without the key: %v, want a key_missing refusal", err)
		}
	}
	if n := rejectedWith(t, reader, securitysignal.ReasonKeyMissing); n != 3 {
		t.Fatalf("%d refusals counted with key_missing, want 3", n)
	}
	if got := stored(t, pool, "platform.inspection_disabled"); len(got) != 0 {
		t.Fatalf("signals stored without the key: %+v", got)
	}

	raised, err := ing.RaiseDroppedSignals(ctx, pool)
	if err != nil || !raised {
		t.Fatalf("raise: %v %v", raised, err)
	}
	if raised, err := ing.RaiseDroppedSignals(ctx, pool); err != nil || raised {
		t.Fatalf("a second raise in one episode: %v %v", raised, err)
	}
	// More drops in the same episode are counted, never raised again.
	_ = ingest(t, pool, ing, fixtureSignal(c.now()))
	if raised, err := ing.RaiseDroppedSignals(ctx, pool); err != nil || raised {
		t.Fatalf("a raise after more drops in one episode: %v %v", raised, err)
	}
	dropped := stored(t, pool, securitysignal.TypeSignalDropped)
	if len(dropped) != 1 {
		t.Fatalf("%d platform.signal_dropped, want 1: %+v", len(dropped), dropped)
	}
	d := dropped[0]
	if !strings.HasPrefix(d.DedupKey, securitysignal.FallbackKeyID+":") || d.Count != 3 ||
		len(d.Labels) != 1 || d.Labels[0] != securitysignal.ReasonKeyMissing {
		t.Fatalf("raised %+v, want the unkeyed marker, count 3 and the label key_missing", d)
	}

	// The key arrives: signals are stored with it, and the episode is over.
	writeFile(t, dir, "hmac.json", symmetricFile(keyA()))
	c.advance(ReloadInterval)
	set.Refresh()
	if err := ingest(t, pool, ing, fixtureSignal(c.now())); err != nil {
		t.Fatalf("ingest with the key: %v", err)
	}
	if got := stored(t, pool, "platform.inspection_disabled"); len(got) != 1 || !strings.HasPrefix(got[0].DedupKey, keyA().ID+":") {
		t.Fatalf("stored %+v, want one signal keyed with %s", got, keyA().ID)
	}
	if raised, _ := ing.RaiseDroppedSignals(ctx, pool); raised {
		t.Fatal("raised with no new drop")
	}

	// A second episode: the key goes away again (a switchable source; the
	// file loader keeps its last good key) and one more signal is raised.
	sw := &switchable{set: set}
	ing2 := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: sw, Now: c.now})
	_ = ingest(t, pool, ing2, fixtureSignal(c.now()))
	if raised, err := ing2.RaiseDroppedSignals(ctx, pool); err != nil || !raised {
		t.Fatalf("episode 1 of the switchable source: %v %v", raised, err)
	}
	sw.on.Store(true)
	if err := ingest(t, pool, ing2, fixtureSignal(c.now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	sw.on.Store(false)
	_ = ingest(t, pool, ing2, fixtureSignal(c.now()))
	_ = ingest(t, pool, ing2, fixtureSignal(c.now()))
	if raised, err := ing2.RaiseDroppedSignals(ctx, pool); err != nil || !raised {
		t.Fatalf("episode 2: %v %v", raised, err)
	}
	dropped = stored(t, pool, securitysignal.TypeSignalDropped)
	if len(dropped) != 3 || dropped[1].Count != 1 || dropped[2].Count != 2 {
		t.Fatalf("raised %+v, want one per episode with its count", dropped)
	}
}

// An Argo CD style double sync changes no dedup_key and no pseudonym: the
// same key files read on two successive starts give the same dedup_key for
// one fixture signal and the same sink key; a key file regenerated by
// mistake gives a different key id prefix.
func TestDoubleSyncKeepsDedupKeysAndPseudonyms(t *testing.T) {
	pool := newPool(t)
	dir := t.TempDir()
	sinks := filepath.Join(dir, "sinks")
	if err := os.Mkdir(sinks, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "hmac.json", symmetricFile(keyA()))
	writeFile(t, sinks, "siem.json", symmetricFile(keyB()))
	vars := map[string]string{HMACKeyFileEnv: filepath.Join(dir, "hmac.json"), SinkKeysDirEnv: sinks, SinkNamesEnv: "siem"}
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

	// Each sync is a new process: a fresh Load and a fresh ingester, an hour
	// apart, so no coalescing window joins the two rows.
	sync := func(n int) (dedup, pseudonym string) {
		at := start.Add(time.Duration(n) * time.Hour)
		set := Load(Config{Logger: discard(), Lookup: env(vars)})
		ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: set, Now: func() time.Time { return at }})
		if err := ingest(t, pool, ing, fixtureSignal(at)); err != nil {
			t.Fatalf("sync %d: %v", n, err)
		}
		rows := stored(t, pool, "platform.inspection_disabled")
		sinkKeys, err := set.PseudonymKeys("siem")
		if err != nil {
			t.Fatalf("sync %d: %v", n, err)
		}
		mac := hmac.New(sha256.New, sinkKeys[0].Secret)
		mac.Write([]byte("00000000-0000-4000-8000-000000000001"))
		return rows[len(rows)-1].DedupKey, fmt.Sprintf("%s:%x", sinkKeys[0].ID, mac.Sum(nil))
	}
	dedup1, pseudo1 := sync(1)
	dedup2, pseudo2 := sync(2)
	if dedup1 != dedup2 || pseudo1 != pseudo2 {
		t.Fatalf("a second sync changed the dedup_key (%s, %s) or a pseudonym (%s, %s)", dedup1, dedup2, pseudo1, pseudo2)
	}
	if !strings.HasPrefix(dedup1, keyA().ID+":") {
		t.Fatalf("dedup_key %s is not keyed with %s", dedup1, keyA().ID)
	}

	// A key file regenerated by mistake (a new key under a new id, as the
	// bootstrap names them) shows in the prefix.
	regenerated := SymmetricKey{ID: "2026-12-regen", Secret: []byte(strings.Repeat("r", 44)), Created: day2}
	writeFile(t, dir, "hmac.json", symmetricFile(regenerated))
	dedup3, _ := sync(3)
	if dedup3 == dedup1 || !strings.HasPrefix(dedup3, regenerated.ID+":") {
		t.Fatalf("a regenerated key gave %s, want a different key id prefix than %s", dedup3, dedup1)
	}
}
