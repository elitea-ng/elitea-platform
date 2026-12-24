package security_test

// The signal read API against PostgreSQL (ADR-0058 E5.2a, issue 2404):
// signals of two projects and of the platform partition, appended through
// the ledger; the central list returns all, the project list one project;
// the type, severity, confidence and time range filters and the paging are
// correct; an epoch link row is never a signal. Skipped without
// ELITEA_TEST_DATABASE_URL, like every other *_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

func newLedgerPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	databaseName := fmt.Sprintf("elitea_signal_read_it_%d_%d", os.Getpid(), time.Now().UnixNano())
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
	signaltest.ApplyLedger(t, pool)
	return pool
}

var base = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type seed struct {
	project    int64
	typ        string
	severity   securitysignal.Severity
	confidence securitysignal.Confidence
	at         time.Duration
	affected   bool
}

// appendSignals appends the seeds through the ledger and returns their event
// ids in seed order.
func appendSignals(t *testing.T, pool *pgxpool.Pool, seeds []seed) []string {
	t.Helper()
	ctx := context.Background()
	appender := securitysignal.NewAppender(nil)
	ids := make([]string, len(seeds))
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for i, s := range seeds {
			category, _, _ := cutType(s.typ)
			actor := securitysignal.Actor{Type: "system", ID: "elitea-main"}
			if s.affected {
				surrogate, err := securitysignal.SurrogateFor(ctx, tx, 4242)
				if err != nil {
					return err
				}
				actor = securitysignal.Actor{Type: "user", ID: surrogate, Role: security.ActorRoleAffected}
			}
			var detector *securitysignal.SignalDetector
			if s.confidence != "" {
				detector = &securitysignal.SignalDetector{Component: "elitea-llm-gateway", Name: "fixture", Type: "pattern"}
			}
			ids[i] = uuid.NewString()
			if _, err := appender.Append(ctx, tx, securitysignal.Entry{
				EventID: ids[i], Time: base.Add(s.at), ProjectID: objectids.ProjectIDFromTestNumber(uint64(s.project)), Actor: actor,
				Signal: securitysignal.Signal{
					Type: s.typ, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: category,
					Severity: s.severity, Confidence: s.confidence, Detector: detector, Origin: securitysignal.OriginServer,
				},
			}); err != nil {
				return fmt.Errorf("append %d: %w", i, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func cutType(typ string) (string, string, bool) {
	for i := range len(typ) {
		if typ[i] == '.' {
			return typ[:i], typ[i+1:], true
		}
	}
	return typ, "", false
}

func readRouter(pool *pgxpool.Pool) chi.Router {
	h := security.NewHandler(security.NewPostgresStore(pool))
	r := chi.NewRouter()
	r.Get("/admin"+security.AdminListPath, h.AdminList)
	r.Get("/admin"+security.AdminDetailPath, h.AdminDetail)
	r.Get("/elitea_core"+security.ProjectListPath, h.ProjectList)
	r.Get("/elitea_core"+security.ProjectDetailPath, h.ProjectDetail)
	return r
}

func list(t *testing.T, r http.Handler, path string, query url.Values) security.SignalList {
	t.Helper()
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", target, rec.Code, rec.Body.String())
	}
	var out security.SignalList
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func idsOf(l security.SignalList) []string {
	out := make([]string, len(l.Signals))
	for i, s := range l.Signals {
		out[i] = s.SignalID
	}
	return out
}

// pick returns ids at the indexes, newest first (the seeds' at grows with
// the index).
func pick(ids []string, indexes ...int) []string {
	var out []string
	for i := len(indexes) - 1; i >= 0; i-- {
		out = append(out, ids[indexes[i]])
	}
	return out
}

func TestReadAPIScopesFiltersAndPagesAgainstTheLedger(t *testing.T) {
	pool := newLedgerPool(t)
	ids := appendSignals(t, pool, []seed{
		{7, "prompt.injection", "high", "medium", 1 * time.Minute, false},    // 0
		{7, "prompt.injection", "high", "low", 2 * time.Minute, false},       // 1
		{7, "access.authz_denied", "medium", "", 3 * time.Minute, true},      // 2
		{8, "prompt.injection", "critical", "high", 4 * time.Minute, false},  // 3
		{8, "access.authz_denied", "low", "", 5 * time.Minute, false},        // 4
		{0, "platform.control_disabled", "high", "", 6 * time.Minute, false}, // 5
		{0, "platform.chain_broken", "critical", "", 7 * time.Hour, false},   // 6
	})
	r := readRouter(pool)

	// Scope: the central list returns every partition, the project list one.
	if got := idsOf(list(t, r, "/admin/security_signals", nil)); !slices.Equal(got, pick(ids, 0, 1, 2, 3, 4, 5, 6)) {
		t.Fatalf("central list = %v", got)
	}
	if got := idsOf(list(t, r, "/elitea_core/security_signals/prompt_lib/7", nil)); !slices.Equal(got, pick(ids, 0, 1, 2)) {
		t.Fatalf("project 7 list = %v", got)
	}
	if got := idsOf(list(t, r, "/admin/security_signals", url.Values{"project_id": {"0"}})); !slices.Equal(got, pick(ids, 5, 6)) {
		t.Fatalf("central list of the platform partition = %v", got)
	}
	for _, foreign := range []string{ids[3], ids[5]} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet,
			"/elitea_core/security_signals/prompt_lib/7/"+foreign, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("project 7 detail of a foreign signal = %d, want 404", rec.Code)
		}
	}

	// Filters.
	cases := []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"type", url.Values{"type": {"prompt.injection"}}, pick(ids, 0, 1, 3)},
		{"category", url.Values{"category": {"access"}}, pick(ids, 2, 4)},
		{"severity", url.Values{"severity": {"critical"}}, pick(ids, 3, 6)},
		{"two severities", url.Values{"severity": {"high,critical"}}, pick(ids, 0, 1, 3, 5, 6)},
		// No detector from the server reads as high confidence.
		{"min confidence medium", url.Values{"min_confidence": {"medium"}}, pick(ids, 0, 2, 3, 4, 5, 6)},
		{"min confidence high", url.Values{"min_confidence": {"high"}}, pick(ids, 2, 3, 4, 5, 6)},
		{"time range", url.Values{
			"since": {base.Add(2 * time.Minute).Format(time.RFC3339)},
			"until": {base.Add(5 * time.Minute).Format(time.RFC3339)},
		}, pick(ids, 1, 2, 3)},
		{"actor role affected", url.Values{"actor_role": {"affected"}}, pick(ids, 2)},
		{"actor role subject", url.Values{"actor_role": {"subject"}}, pick(ids, 0, 1, 3, 4, 5, 6)},
		{"triage state is accepted and ignored", url.Values{"triage_state": {"open"}}, pick(ids, 0, 1, 2, 3, 4, 5, 6)},
	}
	for _, tc := range cases {
		if got := idsOf(list(t, r, "/admin/security_signals", tc.query)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := idsOf(list(t, r, "/elitea_core/security_signals/prompt_lib/8", url.Values{"severity": {"critical"}})); !slices.Equal(got, pick(ids, 3)) {
		t.Errorf("project 8, critical: %v", got)
	}

	// Paging: pages of 3 walk the whole list once, newest first.
	var walked []string
	query := url.Values{"limit": {"3"}}
	for page := 0; ; page++ {
		if page > 5 {
			t.Fatal("paging does not end")
		}
		l := list(t, r, "/admin/security_signals", query)
		walked = append(walked, idsOf(l)...)
		if l.NextCursor == nil {
			break
		}
		query.Set("cursor", *l.NextCursor)
	}
	if !slices.Equal(walked, pick(ids, 0, 1, 2, 3, 4, 5, 6)) {
		t.Fatalf("paged walk = %v", walked)
	}
}

// The detail of an affected actor keeps actor.role affected and names the
// person by the surrogate the ledger holds, never by the user id.
func TestDetailReturnsTheStoredSurrogateAndRole(t *testing.T) {
	pool := newLedgerPool(t)
	ids := appendSignals(t, pool, []seed{{7, "access.authz_denied", "medium", "", time.Minute, true}})
	rec := httptest.NewRecorder()
	readRouter(pool).ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet,
		"/elitea_core/security_signals/prompt_lib/7/"+ids[0], nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d: %s", rec.Code, rec.Body.String())
	}
	var d security.SignalDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d.Actor.Role != security.ActorRoleAffected || d.Actor.Type != "user" {
		t.Fatalf("actor = %+v", d.Actor)
	}
	if _, err := uuid.Parse(d.Actor.ID); err != nil {
		t.Fatalf("the actor id %q is not a surrogate", d.Actor.ID)
	}
	var body any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if carriesUserID(body, "4242") {
		t.Fatalf("the detail carries the user id: %s", rec.Body.String())
	}
}

// carriesUserID answers whether any value of the decoded body names the user
// id: a number equal to it, or a string holding it as a whole number. A UUID
// is skipped (a surrogate or a random id is not the user id, though its hex
// groups may spell the id's digits by chance), and so are object keys.
func carriesUserID(value any, id string) bool {
	switch v := value.(type) {
	case map[string]any:
		for _, member := range v {
			if carriesUserID(member, id) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if carriesUserID(item, id) {
				return true
			}
		}
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64) == id
	case string:
		if _, err := uuid.Parse(v); err == nil {
			return false
		}
		return containsWord(v, id)
	}
	return false
}

func containsWord(body, word string) bool {
	for i := 0; i+len(word) <= len(body); i++ {
		if body[i:i+len(word)] != word {
			continue
		}
		before := i == 0 || body[i-1] < '0' || body[i-1] > '9'
		after := i+len(word) == len(body) || body[i+len(word)] < '0' || body[i+len(word)] > '9'
		if before && after {
			return true
		}
	}
	return false
}

// The user id check finds the id as a number or a whole-number string, and
// never inside a UUID's hex groups (the flake of a substring scan).
func TestCarriesUserIDIgnoresUUIDs(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"actor":{"id":"ae5936f4-3977-4242-bcde-0123456789ab"}}`, false},
		{`{"actor":{"id":4242}}`, true},
		{`{"labels":["user:4242"]}`, true},
		{`{"actor":{"id":"4242"}}`, true},
		{`{"count":42420}`, false},
	} {
		var body any
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		if got := carriesUserID(body, "4242"); got != tc.want {
			t.Errorf("carriesUserID(%s) = %v, want %v", tc.body, got, tc.want)
		}
	}
}
