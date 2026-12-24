package security_test

// The notice reference lookup against PostgreSQL (ADR-0058 E5.2b, issue
// 2668), over a database built from the whole migration history: fifty
// equal refusals are ingested through the ledger's write path (the first is
// a ledger row, the other 49 fold into its coalescing window, each with its
// own notice reference, E0.5a), the sweeper writes the window's summary, and
// the reference of the 50th refusal resolves to that summary. A reference of
// another project and an unknown reference answer the same 404 body.
// Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// newCorpusPool is an isolated database with the bootstrap schema and every
// shared migration applied.
func newCorpusPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	databaseName := fmt.Sprintf("elitea_signal_reference_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated integration database: %v", err)
	}
	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE "+quoted+" WITH (FORCE)")
		adminPool.Close()
		t.Fatalf("open isolated integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated integration database: %v", err)
		}
		adminPool.Close()
	})
	if err := db.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply shared migrations: %v", err)
	}
	return pool
}

// The refusals fall in the minute window [09:00, 09:01).
var (
	refusalTime = time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC)
	refusalEnd  = time.Date(2026, 12, 2, 9, 1, 0, 0, time.UTC)
)

func refusal(n int, userID int64) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: refusalTime, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)),
		Actor: securitysignal.InputActor{Type: "user", UserID: userID, Role: "affected"},
		Type:  "content.prompt_injection", Disposition: securitysignal.DispositionBlocked,
		ExecutionID: "exec-reference-" + strconv.Itoa(n), ConversationID: uuid.NewString(),
		NoticeReference: securitysignal.NewReference(),
	}
}

func referenceRouter(pool *pgxpool.Pool) chi.Router {
	h := security.NewHandler(security.NewPostgresStore(pool))
	r := chi.NewRouter()
	r.Get("/admin"+security.AdminReferencePath, h.AdminReference)
	r.Get("/elitea_core"+security.ProjectReferencePath, h.ProjectReference)
	return r
}

func serve(t *testing.T, r http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	return rec
}

func TestTheFiftiethRefusalOfAWindowResolvesToItsSummary(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	var userID int64
	if err := pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ('ref-person@autotest.local', 'ref') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	now := refusalTime
	clock := func() time.Time { return now }
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Now: clock})

	var (
		inputs   []securitysignal.Input
		firstRow securitysignal.Row
		windowID int64
	)
	for n := 1; n <= 50; n++ {
		in := refusal(n, userID)
		var (
			row securitysignal.Row
			out securitysignal.Outcome
		)
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			row, out, err = ing.IngestWithOutcome(ctx, tx, in)
			return err
		}); err != nil {
			t.Fatalf("ingest refusal %d: %v", n, err)
		}
		switch {
		case n == 1:
			if out.Coalesced || row.ID == 0 || out.WindowID == 0 {
				t.Fatalf("the first refusal: %+v", out)
			}
			firstRow, windowID = row, out.WindowID
		case !out.Coalesced || out.WindowID != windowID:
			t.Fatalf("refusal %d was not folded into window %d: %+v", n, windowID, out)
		}
		inputs = append(inputs, in)
	}
	fiftieth := inputs[49].NoticeReference
	r := referenceRouter(pool)

	// Before the sweep: the window is open, and the reference resolves to it.
	open := serve(t, r, "/admin/security_signals/references/"+fiftieth)
	if open.Code != http.StatusOK {
		t.Fatalf("the open window's reference: %d %s", open.Code, open.Body.String())
	}
	if got := decode[security.ReferenceResolution](t, open); got.ResolvedTo != security.ResolvedOpenWindow || got.Signal != nil ||
		got.Window == nil || got.Window.Count != 49 || got.Window.ClosedAt != nil {
		t.Fatalf("the open window resolution: %+v", got)
	}

	// The sweeper closes the window with its summary.
	now = refusalEnd.Add(securitysignal.DefaultSweepGrace)
	sweeper, err := securitysignal.NewSweeper(securitysignal.SweeperConfig{DB: pool, Ingester: ing, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := sweeper.Sweep(ctx); err != nil || res.Summarized != 1 {
		t.Fatalf("sweep: %+v (%v)", res, err)
	}
	var summaryEventID string
	if err := pool.QueryRow(ctx, `
SELECT s.event_id::text FROM elitea_runtime.security_signal_windows w
  JOIN elitea_runtime.security_signals s ON s.id = w.summary_signal_id
 WHERE w.id = $1`, windowID).Scan(&summaryEventID); err != nil {
		t.Fatalf("read the window's summary: %v", err)
	}

	for _, path := range []string{
		"/admin/security_signals/references/" + fiftieth,
		"/elitea_core/security_signals/prompt_lib/7/references/" + fiftieth,
	} {
		rec := serve(t, r, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		got := decode[security.ReferenceResolution](t, rec)
		if got.ResolvedTo != security.ResolvedWindowSummary || got.Signal == nil || got.Signal.SignalID != summaryEventID {
			t.Fatalf("%s resolved to %+v, want the window's summary %s", path, got, summaryEventID)
		}
		if got.Signal.Count != 49 || got.Window == nil || got.Window.ClosedAt == nil {
			t.Fatalf("%s: summary count %d, window %+v", path, got.Signal.Count, got.Window)
		}
	}

	// The first refusal's reference resolves to its own ledger row.
	first := decode[security.ReferenceResolution](t, serve(t, r, "/admin/security_signals/references/"+inputs[0].NoticeReference))
	if first.ResolvedTo != security.ResolvedSignal || first.Signal == nil || first.Signal.SignalID != firstRow.EventID || first.Window != nil {
		t.Fatalf("the first refusal resolved to %+v", first)
	}

	// Another project's view, and an unknown reference: the same 404 body.
	otherProject := serve(t, r, "/elitea_core/security_signals/prompt_lib/8/references/"+fiftieth)
	unknown := serve(t, r, "/elitea_core/security_signals/prompt_lib/7/references/"+securitysignal.NewReference())
	unknownCentral := serve(t, r, "/admin/security_signals/references/"+securitysignal.NewReference())
	for name, rec := range map[string]*httptest.ResponseRecorder{"other project": otherProject, "unknown": unknown, "unknown central": unknownCentral} {
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", name, rec.Code)
		}
		if rec.Body.String() != otherProject.Body.String() {
			t.Fatalf("%s answers %q, the other project %q: want the same body", name, rec.Body.String(), otherProject.Body.String())
		}
	}

	// An expired reference: retention deletes the window, and its
	// references go with it. The same 404.
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signal_windows WHERE id = $1`, windowID); err != nil {
		t.Fatalf("expire the window: %v", err)
	}
	expired := serve(t, r, "/admin/security_signals/references/"+fiftieth)
	if expired.Code != http.StatusNotFound || expired.Body.String() != otherProject.Body.String() {
		t.Fatalf("an expired reference: %d %q", expired.Code, expired.Body.String())
	}

	// An event id where a reference is expected: 400, before any lookup.
	if rec := serve(t, r, "/admin/security_signals/references/"+firstRow.EventID); rec.Code != http.StatusBadRequest {
		t.Fatalf("an event id as a reference: %d, want 400", rec.Code)
	}
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return v
}
