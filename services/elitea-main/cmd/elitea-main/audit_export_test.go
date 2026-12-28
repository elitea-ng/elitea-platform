package main

// ADR-0058 E8.7 (#2441): the main metrics listener serves the OTel
// instruments after the hand-written families, with or without an audit
// exporter, and the instruments of every package group are exported once
// they record.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conversationretention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/cache"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// Instruments created in init() bind to the FIRST meter provider a process
// sets, so this package installs Main's once, through the production path.
var mainMeterOnce sync.Once

func mainMeter(t *testing.T) *observability.Provider {
	t.Helper()
	mainMeterOnce.Do(func() {
		if _, err := newMainObservability(context.Background()); err != nil {
			t.Fatalf("newMainObservability: %v", err)
		}
	})
	provider := meterMetrics()
	if provider == nil {
		t.Fatal("newMainObservability did not record its provider")
	}
	return provider
}

func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	return addr
}

// scrapeUntilServed reads GET /metrics from addr, retrying while the
// listener's goroutine has not bound yet (bounded by attempts, not by time).
func scrapeUntilServed(t *testing.T, addr string) string {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	var lastErr error
	for range 200 {
		response, err := client.Get("http://" + addr + "/metrics")
		if err != nil {
			lastErr = err
			time.Sleep(10 * time.Millisecond)
			continue
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	t.Fatalf("the metrics listener at %s never answered: %v", addr, lastErr)
	return ""
}

func TestMetricsListenerServesTheOTelInstrumentsWithAndWithoutAnExporter(t *testing.T) {
	mainMeter(t)
	// One OTel family the listener must carry, recorded through the global
	// provider exactly as an instrument of Main does.
	pass, err := newSpendCapPass(func(context.Context) ([]repos.SpendCapCancel, error) {
		return []repos.SpendCapCancel{{ExecutionID: "run-1"}}, nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pass(context.Background()); err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		env  map[string]string
		pool *pgxpool.Pool
	}{
		"without an audit exporter": {env: map[string]string{}},
	}
	// The exporter's start reconciles the sink records (ADR-0058 E4.1a), so
	// it needs the migrated database; without one, only the case above runs.
	if dbtest.ServerURL() != "" {
		pool, _ := newMigrateTestDatabase(t)
		cases["with an audit exporter"] = struct {
			env  map[string]string
			pool *pgxpool.Pool
		}{env: map[string]string{auditexport.EnvOTLPEndpoint: "http://127.0.0.1:1"}, pool: pool}
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			addr := freeAddr(t)
			testCase.env[auditexport.EnvMetricsAddr] = addr
			lookup := func(key string) (string, bool) { v, ok := testCase.env[key]; return v, ok }
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			_, closeFn, err := auditExportAtBoot(ctx, lookup, profile.Admission{}, testCase.pool,
				breaker.NewMetrics(), nil, nil, nil, nil, nil, auditexport.ChainCheck{}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatalf("auditExportAtBoot: %v", err)
			}
			if closeFn != nil {
				t.Cleanup(func() { _ = closeFn(context.Background()) })
			}
			body := scrapeUntilServed(t, addr)
			hand := strings.Index(body, "# TYPE elitea_breaker_trips_total ")
			otel := strings.Index(body, "# TYPE elitea_runtime_run_caps_reached_total ")
			if hand < 0 || otel < 0 {
				t.Fatalf("the listener lacks the hand-written (%d) or the OTel (%d) family:\n%s", hand, otel, body)
			}
			if otel < hand {
				t.Fatal("the OTel output is written before the hand-written families")
			}
			familyLines(t, body) // no duplicate family, and it parses
		})
	}
}

// An exporter whose sink records cannot be reconciled refuses the start:
// a deployment with an unreachable database must not run without its sinks.
func TestAuditExportAtBootRefusesAnUnreachableSinkRegistry(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	env := map[string]string{auditexport.EnvOTLPEndpoint: "http://127.0.0.1:1", auditexport.EnvMetricsAddr: freeAddr(t)}
	lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
	_, closeFn, err := auditExportAtBoot(context.Background(), lookup, profile.Admission{}, pool,
		breaker.NewMetrics(), nil, nil, nil, nil, nil, auditexport.ChainCheck{}, slog.New(slog.DiscardHandler))
	if err == nil {
		if closeFn != nil {
			_ = closeFn(context.Background())
		}
		t.Fatal("auditExportAtBoot started an exporter whose sink records it could not reconcile")
	}
}

// failingStore is an object store whose reads fail as not found.
type failingStore struct{ storage.ObjectStore }

func (failingStore) Get(context.Context, storage.ObjectRef, *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	return nil, storage.ObjectInfo{}, storage.ErrNotFound
}

// failingRelayDB is a security audit database that cannot be reached.
type failingRelayDB struct{}

func (failingRelayDB) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("unreachable") }
func (failingRelayDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingRow{}
}

type failingRow struct{}

func (failingRow) Scan(...any) error { return errors.New("unreachable") }

// noPolicies, noConversations: the retention pass fails at its gate first.
type noPolicies struct{ conversationretention.Policies }
type noConversations struct{ conversationretention.Store }

func TestEachInstrumentGroupIsExportedAfterItRecords(t *testing.T) {
	provider := mainMeter(t)
	ctx := context.Background()
	for _, group := range []struct {
		name     string
		exercise func(t *testing.T)
		family   string
	}{
		{"credential broker", func(t *testing.T) {
			c, err := cache.New(cache.Limits{MaxEntries: 1, MaxBytes: 1}, nil)
			if err != nil {
				t.Fatal(err)
			}
			c.Get(cache.PartitionKey{TenantProjectID: objectids.ProjectIDFromTestNumber(1)}, nil, time.Now())
		}, "elitea_credential_cache_lookups_total"},
		{"security audit", func(t *testing.T) {
			relay, err := securityaudit.NewRelay(failingRelayDB{}, securityaudit.RelayConfig{
				BacklogAlertThreshold: 1, Logger: slog.New(slog.DiscardHandler),
			})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = relay.Drain(ctx)
		}, "security_audit_relay_errors_total"},
		{"retention", func(t *testing.T) {
			sweeper, err := conversationretention.New(noPolicies{}, noConversations{},
				func(context.Context, objectids.ProjectID, []conversationretention.AttachmentRef) error { return nil },
				func(context.Context) (bool, error) { return false, errors.New("switch unreadable") },
				conversationretention.Config{}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = sweeper.Pass(ctx)
		}, "retention_conversation_errors_total"},
		{"storage", func(*testing.T) {
			_, _, _ = storage.Instrument(failingStore{}, "test").Get(ctx, storage.ObjectRef{}, nil)
		}, "artifact_storage_operation_duration_seconds"},
		{"run caps", func(t *testing.T) {
			pass, err := newSpendCapPass(func(context.Context) ([]repos.SpendCapCancel, error) {
				return []repos.SpendCapCancel{{ExecutionID: "run-7"}}, nil
			}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = pass(ctx)
		}, "elitea_runtime_run_caps_reached_total"},
	} {
		t.Run(group.name, func(t *testing.T) {
			group.exercise(t)
			var body strings.Builder
			if err := provider.WriteTextContext(ctx, &body); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body.String(), "# TYPE "+group.family+" ") {
				t.Fatalf("%s is not in the scrape after exercising %s:\n%s", group.family, group.name, body.String())
			}
		})
	}
}

type failingMetrics struct{}

func (failingMetrics) WriteTextContext(context.Context, io.Writer) error {
	return errors.New("gather failed")
}

// A failing writer answers 500, never a 200 that lacks the families after
// the ones already written.
func TestMetricsMuxAnswers500WhenAWriterFails(t *testing.T) {
	recorder := httptest.NewRecorder()
	metricsMux(mainMetrics{breaker.NewMetrics(), failingMetrics{}}).
		ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusInternalServerError || strings.Contains(recorder.Body.String(), "# TYPE") {
		t.Fatalf("status %d body %q, want 500 and no partial families", recorder.Code, recorder.Body.String())
	}
}
