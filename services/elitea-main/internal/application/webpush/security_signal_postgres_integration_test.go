package webpush_test

// Web push for the security signal notification routes (ADR-0058 decision
// 9, E5.8, issue 2410) against the whole migration history (shared 0373
// recreates the outbox trigger of 0223 with security_signal): the real
// notification dispatcher writes the bell rows, the outbox trigger queues
// them, and the web push dispatcher sends them to a fake push service. A
// security_signal notification of a subscribed recipient of a web_push
// route is enqueued and delivered once, with the three-field payload; a
// route without web_push pushes nothing; a platform-partition row (NULL
// project_id) does not fail the fan-out; the trigger still queues the two
// older types. Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/webpush"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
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
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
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
	databaseName := fmt.Sprintf("elitea_webpush_signal_it_%d_%d", os.Getpid(), time.Now().UnixNano())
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

func createUser(t *testing.T, pool *pgxpool.Pool, email string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id); err != nil {
		t.Fatalf("create %s: %v", email, err)
	}
	return id
}

func subscribe(t *testing.T, repo *repos.WebPushRepository, user int64, endpoint string) {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.SaveSubscription(context.Background(), repos.PushSubscription{
		UserID: user, Endpoint: endpoint, UserAgent: "test",
		P256dh: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
		Auth:   base64.RawURLEncoding.EncodeToString(secret),
	}); err != nil {
		t.Fatal(err)
	}
}

// appendSignal appends one committed ledger row and returns its event id.
func appendSignal(t *testing.T, pool *pgxpool.Pool, project int64, typ string, severity securitysignal.Severity) string {
	t.Helper()
	ctx := context.Background()
	eventID := uuid.NewString()
	category, _, _ := strings.Cut(typ, ".")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppender(nil).Append(ctx, tx, securitysignal.Entry{
			EventID: eventID, Time: time.Now().UTC(), ProjectID: objectids.ProjectIDFromTestNumber(uint64(project)),
			Actor: securitysignal.Actor{Type: "system", ID: "elitea-main"},
			Signal: securitysignal.Signal{
				Type: typ, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: category,
				Severity: severity, Origin: securitysignal.OriginServer,
			},
		})
		return err
	})
	if err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
	return eventID
}

type pushTestVault struct {
	mu    sync.Mutex
	value string
}

func (v *pushTestVault) EnsureAdminHiddenSecret(_ context.Context, _ string, generate func() (string, error)) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.value == "" {
		value, err := generate()
		if err != nil {
			return "", err
		}
		v.value = value
	}
	return v.value, nil
}

func queuedTypes(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT n.event_type FROM elitea_runtime.web_push_queue AS q
  JOIN centry.notifications AS n ON n.id = q.notification_id ORDER BY q.notification_id`)
	if err != nil {
		t.Fatal(err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return types
}

func TestASecuritySignalOfAWebPushRouteIsPushedOnce(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	repo, err := repos.NewWebPushRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Header.Get("Urgency") != "high" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)

	pushed := createUser(t, pool, "push-auditor@autotest.local")
	bellOnly := createUser(t, pool, "push-bell-only@autotest.local")
	subscribe(t, repo, pushed, server.URL+"/pushed")
	subscribe(t, repo, bellOnly, server.URL+"/bell-only")
	// Both recipients hold the central view: a recipient without it gets no
	// platform-partition signal (the recipient scope, notify/scope.go), and
	// this test pushes one. The default route, which reaches every holder
	// of the central view, is turned off so only the two routes below send.
	for _, user := range []int64{pushed, bellOnly} {
		if tag, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = 'security_auditor' AND mode = 'administration'`, user); err != nil ||
			tag.RowsAffected() != 1 {
			t.Fatalf("assign the central view to %d: %v", user, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_notification_routes SET enabled = false WHERE is_default`); err != nil {
		t.Fatal(err)
	}
	store := notify.NewStore(pool)
	for _, r := range []struct {
		user     int64
		channels []notify.Channel
	}{
		{pushed, []notify.Channel{notify.ChannelBell, notify.ChannelWebPush}},
		{bellOnly, []notify.Channel{notify.ChannelBell}},
	} {
		if _, err := store.CreateRoute(ctx, notify.Route{
			Name: fmt.Sprintf("route of %d", r.user), Enabled: true,
			MinSeverity: securitysignal.SeverityHigh, MinConfidence: securitysignal.ConfidenceMedium,
			IncludeFloorTypes: true,
			Recipients:        notify.Recipients{Kind: notify.RecipientUsers, UserIDs: []int64{r.user}},
			Channels:          r.channels, RateCapPerHour: 20,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// A project signal and a platform-partition one (NULL project_id).
	appendSignal(t, pool, 7, "content.prompt_injection", securitysignal.SeverityCritical)
	appendSignal(t, pool, 0, "platform.control_disabled", securitysignal.SeverityHigh)
	signals, err := notify.NewDispatcher(notify.DispatcherConfig{DB: pool})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signals.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var nullProject int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.notifications
 WHERE event_type = 'security_signal' AND user_id = $1 AND project_id IS NULL`, pushed).Scan(&nullProject); err != nil ||
		nullProject != 1 {
		t.Fatalf("platform rows of the pushed recipient = %d (%v), want 1", nullProject, err)
	}
	if got := queuedTypes(t, pool); len(got) != 4 {
		t.Fatalf("queued %v, want the four security_signal rows of the two subscribed recipients", got)
	}

	// The fan-out over the real outbox: the NULL project row scans, the
	// bell-only route's rows push nothing, each payload is three fields.
	if taken, err := repo.FanOut(ctx, 10, webpush.BuildPayload, time.Now().Add(webpush.TTL)); err != nil || taken != 4 {
		t.Fatalf("fan out = %d, %v", taken, err)
	}
	rows, err := pool.Query(ctx, `
SELECT d.payload::text, d.urgency, s.user_id::bigint FROM elitea_runtime.web_push_deliveries AS d
  JOIN centry.push_subscriptions AS s ON s.id = d.subscription_id ORDER BY d.notification_id`)
	if err != nil {
		t.Fatal(err)
	}
	type delivery struct {
		payload, urgency string
		user             int64
	}
	deliveries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (delivery, error) {
		var d delivery
		err := row.Scan(&d.payload, &d.urgency, &d.user)
		return d, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 2 {
		t.Fatalf("deliveries %+v, want the pushed recipient's two", deliveries)
	}
	for _, d := range deliveries {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(d.payload), &decoded); err != nil {
			t.Fatal(err)
		}
		if d.user != pushed || d.urgency != "high" || len(decoded) != 3 ||
			decoded["title"] == nil || decoded["severity"] == nil || decoded["link"] == nil {
			t.Fatalf("delivery %+v, want three fields to the pushed recipient", d)
		}
	}

	// Sent once to the fake push service; a second pass sends nothing.
	logger := slog.New(slog.DiscardHandler)
	service := webpush.NewService(webpush.NewKeySource(&pushTestVault{}, logger),
		webpush.SettingsFunc(func(context.Context) bool { return true }), "mailto:ops@example.com")
	dispatcher, err := webpush.NewDispatcher(repo, service, server.Client(), logger)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := dispatcher.Dispatch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("sends = %d, want 2 (the two signals, once each)", hits.Load())
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.web_push_deliveries`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("deliveries left %d (%v)", left, err)
	}
}

// Shared 0373: the trigger queues security_signal and still the two older
// types, and nothing else.
func TestTheOutboxTriggerQueuesSecuritySignalAndTheOlderTypes(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	repo, err := repos.NewWebPushRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	// A rerun of the file changes nothing.
	body, err := fs.ReadFile(migrations.Files, "shared/0373_web_push_security_signal.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("rerun 0373: %v", err)
	}
	user := createUser(t, pool, "push-trigger@autotest.local")
	subscribe(t, repo, user, "https://push.example.com/trigger")
	for _, eventType := range []string{"run_finished", "chat_mention", "agent_approval_required", "security_signal"} {
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES ($1::uuid, FALSE, NULL, $2, '{}'::jsonb, $3, now(), now())`, uuid.NewString(), user, eventType); err != nil {
			t.Fatal(err)
		}
	}
	if got := queuedTypes(t, pool); !slices.Equal(got, []string{"run_finished", "agent_approval_required", "security_signal"}) {
		t.Fatalf("queued %v", got)
	}
}
