package runevidence

// The blocked notice of the guardrail notices route (ADR-0058 E6.1b, issue
// 2679) against a REAL PostgreSQL built from the ledgered migration corpus
// (dbtest template, copied per test): the reference resolves from
// elitea_runtime.security_signal_references through the verdict's event_id,
// for a ledger row and for a signal folded into a coalescing window; a
// verdict with no reference gives a notice without one; the settings come
// from centry.platform_config. Runs when ELITEA_TEST_DATABASE_URL is set;
// skips otherwise.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

const (
	noticesDatabaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	noticesBootstrapSchema = "../../../infra/db/migrations/001_initial.sql"
)

var (
	noticesTemplate string
	noticesDBSeq    atomic.Uint64
)

func TestMain(m *testing.M) {
	databaseURL := testpg.DSN(os.Getenv(noticesDatabaseURLEnv))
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
	templateName, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	adminPool.Close()
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build notices template: %v\n", err)
		os.Exit(1)
	}
	noticesTemplate = templateName
	os.Exit(m.Run())
}

func newNoticesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(noticesDatabaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the notices integration tests", noticesDatabaseURLEnv)
	}
	if noticesTemplate == "" {
		t.Fatal("TestMain did not build the notices template")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	databaseName := fmt.Sprintf("elitea_notices_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), noticesDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, noticesTemplate, databaseName); err != nil {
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
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

const (
	// The event ids of the run's verdicts.
	evBlocked  = "0193a000-0000-7000-8000-000000000001" // a ledger row with a reference
	evFolded   = "0193a000-0000-7000-8000-000000000002" // folded into a window with a reference
	evNoSignal = "0193a000-0000-7000-8000-000000000003" // no signal at all
	evOther    = "0193a000-0000-7000-8000-000000000004" // a ledger row of ANOTHER project
	refLedger  = "0a0a0a0a0a0a4a0a8a0a0a0a0a0a0a01"
	refWindow  = "0b0b0b0b0b0b4b0b8b0b0b0b0b0b0b02"
	refOther   = "0c0c0c0c0c0c4c0c8c0c0c0c0c0c0c03"
)

func seedNoticeRun(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	p3, p4 := objectids.ProjectIDFromTestNumber(3).String(), objectids.ProjectIDFromTestNumber(4).String()
	hash := `'\x` + strings.Repeat("00", 32) + `'::bytea`
	for _, statement := range []string{
		// Four refusals of run exec-bn-1 by user 8 in project 3, and one
		// masked verdict (no blocked notice).
		`INSERT INTO gateway.guardrail_verdicts
       (project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels, event_id)
VALUES ('` + p3 + `', '00000000-0000-0000-0000-000000000008', 'exec-bn-1', '/llm/v1/chat/completions', 'input', 'Credential leaks', 'secrets', 'secrets', 'block', 'blocked', 'closed', '{github-token}', '` + evBlocked + `'),
       ('` + p3 + `', '00000000-0000-0000-0000-000000000008', 'exec-bn-1', '/llm/v1/chat/completions', 'output', 'Prompt attacks', 'injection', 'prompt_injection', 'block', 'blocked', 'closed', '{jailbreak}', '` + evFolded + `'),
       ('` + p3 + `', '00000000-0000-0000-0000-000000000008', 'exec-bn-1', '/llm/v1/chat/completions', 'input', 'Cloud moderation', 'azure', 'azure', 'block', 'error_closed', 'closed', '{detector_error}', '` + evNoSignal + `'),
       ('` + p3 + `', '00000000-0000-0000-0000-000000000008', 'exec-bn-1', '/llm/v1/chat/completions', 'input', 'Legacy row', 'regex', 'regex', 'block', 'blocked', 'closed', '{}', NULL),
       ('` + p3 + `', '00000000-0000-0000-0000-000000000008', 'exec-bn-1', '/llm/v1/chat/completions', 'output', 'Strays', 'other', 'regex', 'block', 'blocked', 'closed', '{}', '` + evOther + `'),
       ('` + p3 + `', '00000000-0000-0000-0000-000000000008', 'exec-bn-1', '/llm/v1/chat/completions', 'input', 'Personal data', 'pii', 'personal_data', 'mask', 'masked', 'open', '{email}', gen_random_uuid())`,
		// The ledger row of the first verdict, in partition 3 (its project GUID), with its
		// reference.
		`INSERT INTO elitea_runtime.security_signals
       (partition, epoch, partition_seq, event_id, project_guid, signal_type, category, severity, occurred_at, canonical, prev_hash, hash)
VALUES ('` + p3 + `', 1, 1, '` + evBlocked + `', '` + p3 + `', 'content.secret', 'content', 'high', now(), '{}'::bytea, ` + hash + `, ` + hash + `),
       ('` + p4 + `', 1, 1, '` + evOther + `', '` + p4 + `', 'content.secret', 'content', 'high', now(), '{}'::bytea, ` + hash + `, ` + hash + `)`,
		`INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, created_at)
SELECT '` + refLedger + `'::uuid, id, now() FROM elitea_runtime.security_signals WHERE event_id = '` + evBlocked + `'`,
		// The verdict's event id is in project 4's ledger: a forged
		// verdict row must not reach another partition's reference.
		`INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, created_at)
SELECT '` + refOther + `'::uuid, id, now() FROM elitea_runtime.security_signals WHERE event_id = '` + evOther + `'`,
		// The second verdict's signal was folded into a window of partition 3 (its project GUID).
		`INSERT INTO elitea_runtime.security_signal_windows
       (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen, count, folded_event_ids)
VALUES ('k-1', now() - interval '1 minute', now(), '` + p3 + `', '` + p3 + `', 'content.prompt_injection', gen_random_uuid(), now(), now(), 2,
        ARRAY['` + evFolded + `'::uuid])`,
		`INSERT INTO elitea_runtime.security_signal_references (reference, window_id, created_at)
SELECT '` + refWindow + `'::uuid, id, now() FROM elitea_runtime.security_signal_windows WHERE window_key = 'k-1'`,
		// The organisation names the control and shows no disclosure.
		`INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES
       ('security_signals', 'notice_show_control_name', 'true'::jsonb, now() AT TIME ZONE 'UTC'),
       ('security_signals', 'disclosure_text', '""'::jsonb, now() AT TIME ZONE 'UTC')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
}

// AC (E6.1b #2679): the reference of a verdict row resolves from
// security_signal_references (a ledger row, or the window that folded the
// signal) and is sent; a verdict row with no reference gives a notice
// without one; the settings are read from the section.
func TestGuardrailNoticesResolveTheReferenceFromTheLedger(t *testing.T) {
	pool := newNoticesPool(t)
	seedNoticeRun(t, pool)
	steps, err := repos.ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(steps, nil, WithNoticeSettings(platformconfig.NewSecurityNoticeReader(pool)))
	recorder := serve(t, NoticesPath, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/exec-bn-1", handler.GuardrailNotices)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
	got := decode[NoticesResponse](t, recorder)
	want := map[string]BlockedNotice{
		"Credential leaks": {Kind: "guardrail", Stage: "input", Policy: "Credential leaks", Reference: refLedger},
		"Prompt attacks":   {Kind: "guardrail", Stage: "output", Policy: "Prompt attacks", Reference: refWindow},
		"Cloud moderation": {Kind: "guardrail", Stage: "input", Policy: "Cloud moderation"},
		"Legacy row":       {Kind: "guardrail", Stage: "input", Policy: "Legacy row"},
		"Strays":           {Kind: "guardrail", Stage: "output", Policy: "Strays"},
	}
	seen := 0
	for _, n := range got.Notices {
		if n.Kind == NoticeRedacted {
			if n.BlockedNotice != nil {
				t.Errorf("a redaction has a blocked notice: %+v", n.BlockedNotice)
			}
			continue
		}
		w, ok := want[n.Guardrail]
		if !ok || n.BlockedNotice == nil || *n.BlockedNotice != w {
			t.Errorf("%s: blocked notice = %+v, want %+v", n.Guardrail, n.BlockedNotice, w)
		}
		seen++
	}
	if seen != len(want) || len(got.BlockedNotices) != len(want) {
		t.Fatalf("notices = %+v / blocked = %+v", got.Notices, got.BlockedNotices)
	}
	if strings.Contains(recorder.Body.String(), refOther) {
		t.Fatalf("another project's reference was sent: %s", recorder.Body)
	}
	// Another member of the project reads nothing of the run.
	router := chi.NewRouter()
	router.Get(NoticesPath, handler.GuardrailNotices)
	request := httptest.NewRequest(http.MethodGet, "/guardrail_notices/prompt_lib/00000000-0000-0000-0000-000000000003/exec-bn-1", nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000009", UserID: "00000000-0000-0000-0000-000000000009"}))
	other := httptest.NewRecorder()
	router.ServeHTTP(other, request)
	if body := other.Body.String(); other.Code != http.StatusOK || strings.Contains(body, refLedger) || strings.Contains(body, refWindow) {
		t.Fatalf("another member read %d %s", other.Code, body)
	}
}
