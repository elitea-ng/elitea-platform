package securitycontent

// The excerpt switch route against a real PostgreSQL built from the
// ledgered migration corpus (ADR-0058 E7.2a, issue 2430): the row, its
// config.changed security audit event and platform.sink_changed in one
// transaction, and the permission gate the router puts in front of it
// (models.project_settings.edit, resolved in the path project). Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

const (
	contentDatabaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	contentBootstrapSchema = "../../../infra/db/migrations/001_initial.sql"
	editPermission         = "models.project_settings.edit"
)

var (
	contentTemplate string
	contentDBSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(contentDatabaseURLEnv))
	if databaseURL == "" {
		os.Exit(m.Run())
	}
	ctx, cancel := dbtest.BuildContext(context.Background())
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open admin pool: %v\n", err)
		cancel()
		os.Exit(1)
	}
	contentTemplate, err = dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build the template: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func newContentPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(contentDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the excerpt switch integration tests", contentDatabaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	name := fmt.Sprintf("elitea_content_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), contentDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, contentTemplate, name); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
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
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

// projectResolver grants permissions in one project only.
type projectResolver struct {
	project string
	granted []string
}

func (r projectResolver) ResolvePermissions(_ context.Context, _ auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
	if projectID != r.project {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41)}, nil
	}
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41), Permissions: r.granted}, nil
}

// gatedRouter is the route pair behind the router's gate.
func gatedRouter(pool *pgxpool.Pool, resolver auth.PermissionResolver) http.Handler {
	h := NewHandler(PostgresStore{Pool: pool})
	gate := apimw.RequireResolvedPermissions(resolver, auth.PermissionModeDefault, editPermission)
	router := chi.NewRouter()
	router.With(gate).Get(ProjectPath, h.Get)
	router.With(gate).Put(ProjectPath, h.Put)
	return router
}

func call(t *testing.T, router http.Handler, method string, project int, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, fmt.Sprintf("/security_content/prompt_lib/%s", objectids.V4FromTestNumber[objectids.ProjectID](uint64(project))), bytes.NewBufferString(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"}))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	out := map[string]any{}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return rec.Code, out
}

// switchEvent is the part of a stored config.changed event the tests read.
type switchEvent struct {
	ProjectGUID  string   `json:"project_guid"`
	Action       string   `json:"action"`
	Reasons      []string `json:"reasons"`
	PrincipalRef string   `json:"principal_ref"`
}

// auditEvents answers the config.changed events of the switch, in order.
func auditEvents(t *testing.T, pool *pgxpool.Pool) []switchEvent {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event FROM elitea_runtime.security_audit_outbox WHERE event_type = $1 ORDER BY seq`,
		string(securityaudit.TypeConfigChanged))
	if err != nil {
		t.Fatal(err)
	}
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	var out []switchEvent
	for _, raw := range raws {
		var envelope struct {
			Data switchEvent `json:"data"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Data.Action == signalconfig.ActionSecuritySignalsExcerptSet {
			out = append(out, envelope.Data)
		}
	}
	return out
}

// allowExcerpts sets the platform ceiling to excerpt (idempotent).
func allowExcerpts(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('security_signals', 'content_level_ceiling', '"excerpt"', now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
}

func contentRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_project_content`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestExcerptSwitchAuditsAndRaisesTheSignal(t *testing.T) {
	pool := newContentPool(t)
	signaltest.ApplyLedger(t, pool)
	signaltest.Install(t)
	router := gatedRouter(pool, projectResolver{project: p7.String(), granted: []string{editPermission}})

	// No row is off; the platform ceiling is metadata, so no excerpt is
	// available, and turning the switch on is refused with 409: no row, no
	// audit event, no signal.
	if code, got := call(t, router, http.MethodGet, 7, ""); code != http.StatusOK || got["excerpt_enabled"] != false || got["excerpt_available"] != false {
		t.Fatalf("GET with no row = %d %v", code, got)
	}
	if code, _ := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusConflict {
		t.Fatalf("PUT on under a metadata ceiling = %d, want 409", code)
	}
	if events, signals := auditEvents(t, pool), signaltest.SignalsOf(t, pool, securitysignal.TypeSinkChanged); len(events) != 0 || len(signals) != 0 || contentRows(t, pool) != 0 {
		t.Fatalf("a refused on wrote %d events, %d signals, %d rows", len(events), len(signals), contentRows(t, pool))
	}
	allowExcerpts(t, pool)

	// On: one config.changed and one platform.sink_changed, in the
	// platform partition, naming the project.
	if code, got := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusOK || got["excerpt_enabled"] != true {
		t.Fatalf("PUT on = %d %v", code, got)
	}
	events := auditEvents(t, pool)
	signals := signaltest.SignalsOf(t, pool, securitysignal.TypeSinkChanged)
	if len(events) != 1 || len(signals) != 1 {
		t.Fatalf("on: %d config.changed and %d platform.sink_changed, want one each", len(events), len(signals))
	}
	s := signals[0]
	if change, _ := s.Label(securitysignal.LabelChange); change != securitysignal.SinkChangeExcerptEnabled {
		t.Fatalf("the signal's change is %q: %v", change, s.Labels)
	}
	if project, _ := s.Label(securitysignal.LabelProject); project != p7.String() || !s.ProjectID.IsZero() || s.Severity != securitysignal.SeverityHigh {
		t.Fatalf("the signal: project label %q, partition %s, severity %s", project, s.ProjectID, s.Severity)
	}
	if events[0].ProjectGUID != p7.String() || events[0].PrincipalRef != "user:00000000-0000-0000-0000-000000000041" || !slices.Contains(events[0].Reasons, "excerpt_enabled:true") {
		t.Fatalf("the audit event: %+v", events[0])
	}
	var stored bool
	var author objectids.UserID
	if err := pool.QueryRow(context.Background(), `SELECT excerpt_enabled, updated_by FROM elitea_runtime.security_signal_project_content WHERE project_id = $1`, p7).Scan(&stored, &author); err != nil || !stored || author != objectids.UserIDFromTestNumber(41) {
		t.Fatalf("the row: %v %s %v", stored, author, err)
	}

	// On again: an audit event, no second signal.
	if code, _ := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusOK {
		t.Fatalf("PUT on again = %d", code)
	}
	// Off: one config.changed, no signal.
	if code, got := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": false}`); code != http.StatusOK || got["excerpt_enabled"] != false {
		t.Fatalf("PUT off = %d %v", code, got)
	}
	if events, signals := auditEvents(t, pool), signaltest.SignalsOf(t, pool, securitysignal.TypeSinkChanged); len(events) != 3 || len(signals) != 1 {
		t.Fatalf("after on again and off: %d config.changed and %d platform.sink_changed, want 3 and 1", len(events), len(signals))
	}

	// Under the excerpt ceiling it is available; the GET still says only
	// the two booleans.
	code, got := call(t, router, http.MethodGet, 7, "")
	if code != http.StatusOK || got["excerpt_available"] != true || len(got) != 2 {
		t.Fatalf("GET under an excerpt ceiling = %d %v", code, got)
	}

	// The ceiling lowered while the switch is on: turning it off is still
	// allowed, turning it on again is not.
	if code, _ := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusOK {
		t.Fatalf("PUT on = %d", code)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE centry.platform_config SET value = '"reference"' WHERE section = 'security_signals' AND key = 'content_level_ceiling'`); err != nil {
		t.Fatal(err)
	}
	if code, got := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": false}`); code != http.StatusOK || got["excerpt_enabled"] != false || got["excerpt_available"] != false {
		t.Fatalf("PUT off under a lowered ceiling = %d %v", code, got)
	}
	if code, _ := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusConflict {
		t.Fatalf("PUT on under a lowered ceiling = %d, want 409", code)
	}
}

// The signal path never blocks the write: with no signal producer
// installed (or one that fails) the switch is still saved and audited.
func TestExcerptSwitchSavesWithoutTheSignalPath(t *testing.T) {
	pool := newContentPool(t)
	allowExcerpts(t, pool)
	router := gatedRouter(pool, projectResolver{project: p7.String(), granted: []string{editPermission}})
	if code, _ := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusOK {
		t.Fatalf("PUT on = %d", code)
	}
	if events := auditEvents(t, pool); len(events) != 1 {
		t.Fatalf("%d config.changed, want 1", len(events))
	}
}

// A caller without models.project_settings.edit is refused on both routes,
// and so is a caller who holds it in another project. Nothing is written.
func TestExcerptSwitchRefusals(t *testing.T) {
	pool := newContentPool(t)
	for name, resolver := range map[string]projectResolver{
		"no permission":          {project: p7.String(), granted: []string{"models.project_context.view", "models.project_context.edit"}},
		"admin of another":       {project: "8", granted: []string{editPermission}},
		"no project role at all": {project: p7.String()},
	} {
		router := gatedRouter(pool, resolver)
		allowExcerpts(t, pool)
		if code, _ := call(t, router, http.MethodGet, 7, ""); code != http.StatusForbidden {
			t.Errorf("%s: GET = %d, want 403", name, code)
		}
		if code, _ := call(t, router, http.MethodPut, 7, `{"excerpt_enabled": true}`); code != http.StatusForbidden {
			t.Errorf("%s: PUT = %d, want 403", name, code)
		}
	}
	if rows := contentRows(t, pool); rows != 0 {
		t.Fatalf("a refused write left %d rows", rows)
	}
	if events := auditEvents(t, pool); len(events) != 0 {
		t.Fatalf("a refused write audited %d events", len(events))
	}
}
