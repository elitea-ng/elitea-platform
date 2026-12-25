package conversations_test

// access.cross_tenant from the 404 to the ledger row (ADR-0058 E2, exit
// criterion 6 of #2356, #3446), on a database built from the shipped
// migration corpus. Members of project A ask for a conversation of
// project B and for an attachment of another conversation of B. Each answer
// is the 404 of an id that exists nowhere, byte for byte and query for
// query, and hands one candidate to the production signal buffer; the
// buffer's drain checks it and stores one access.cross_tenant per foreign
// item in B's partition, with the caller as a surrogate and the route of the
// request. A repeat of the same item folds into its row.
// The audit trail holds the same rows, with the same content, before and
// after. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

var (
	e2eProjectA = objectids.ProjectIDFromTestNumber(1) // the bootstrap project, with its tenant history
	e2eProjectB = objectids.ProjectIDFromTestNumber(2) // another project: only the record of its runs is read
)

// e2eBMember is a member of project B.
var e2eBMember = objectids.UserIDFromTestNumber(9102)

// newCorpusPool is a converted database: project A is the default project, with
// its tenant history.
// The two callers of project A.
var (
	e2eProber  = objectids.UserIDFromTestNumber(9101)
	e2eFetcher = objectids.UserIDFromTestNumber(9103)
)

func newCorpusPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

// seedTwoProjects makes both callers members of A and strangers to B, and
// records one run in B for each of B's conversations. It writes two rows
// of the audit trail, one per project.
func seedTwoProjects(t *testing.T, pool *pgxpool.Pool, conversationOfB, attachmentConversationOfB string) {
	t.Helper()
	dbtest.On(pool).CreateProject(t, e2eProjectB, "B")
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{sql: `INSERT INTO auth_core__user (id, email) VALUES ($1, 'prober@example.test'), ($2, 'fetcher@example.test'), ($3, 'b-member@example.test')`,
			args: []any{e2eProber, e2eFetcher, e2eBMember}},
		{sql: `INSERT INTO auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000009101', $1, 'e2e-member'), ('00000000-0000-0000-0000-000000009102', $2, 'e2e-member')`,
			args: []any{e2eProjectA, e2eProjectB}},
		{sql: `INSERT INTO auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, '00000000-0000-0000-0000-000000009101'), ($1, $3, '00000000-0000-0000-0000-000000009101'), ($4, $5, '00000000-0000-0000-0000-000000009102')`,
			args: []any{e2eProjectA, e2eProber, e2eFetcher, e2eProjectB, e2eBMember}},
		{sql: `INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, conversation_uuid) VALUES
  ('e2e-b-conversation', $1, $2::uuid), ('e2e-b-attachment', $1, $3::uuid)`,
			args: []any{e2eProjectB, conversationOfB, attachmentConversationOfB}},
		{sql: `INSERT INTO centry.audit_events (user_guid, project_guid, event_type, action, http_method, http_route, status_code)
VALUES ($1, $2, 'api', 'PUT /api/v2/x', 'PUT', '/api/v2/x', 200), ($3, $4, 'api', 'DELETE /api/v2/y', 'DELETE', '/api/v2/y', 204)`,
			args: []any{e2eProber, e2eProjectA, e2eBMember, e2eProjectB}},
	} {
		if _, err := pool.Exec(context.Background(), q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// auditTrail is every row of the audit trail, in full, in id order.
func auditTrail(t *testing.T, pool *pgxpool.Pool) (int, string) {
	t.Helper()
	var count int
	var rows string
	if err := pool.QueryRow(context.Background(), `
SELECT count(*), coalesce(jsonb_agg(to_jsonb(a) ORDER BY a.id)::text, '[]') FROM centry.audit_events a`).Scan(&count, &rows); err != nil {
		t.Fatal(err)
	}
	return count, rows
}

// crossTenantRow is one stored access.cross_tenant, as this test asserts it,
// with the count of the later signals its coalescing window folded.
type crossTenantRow struct {
	partition, actorType, actorID, api, entity string
	folded                                     int64
}

func crossTenantRows(t *testing.T, pool *pgxpool.Pool) []crossTenantRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT s.partition, c->'actor'->>'type', coalesce(c->'actor'->>'id', ''), coalesce(c->'signal'->>'api', ''),
       c->'signal'->'labels', coalesce(w.count, 0)
  FROM elitea_runtime.security_signals AS s
 CROSS JOIN LATERAL CAST(convert_from(s.canonical, 'UTF8') AS jsonb) AS c
  LEFT JOIN elitea_runtime.security_signal_windows AS w ON w.first_event_id = s.event_id
 WHERE s.signal_type = $1 ORDER BY s.id`, securitysignal.TypeCrossTenant)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []crossTenantRow
	for rows.Next() {
		var row crossTenantRow
		var labels []string
		if err := rows.Scan(&row.partition, &row.actorType, &row.actorID, &row.api, &labels, &row.folded); err != nil {
			t.Fatal(err)
		}
		for _, label := range labels {
			if entity, ok := strings.CutPrefix(label, securitysignal.LabelEntity); ok {
				row.entity = entity
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// surrogateOf is the subject surrogate the ledger issued to userID.
func surrogateOf(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) string {
	t.Helper()
	var surrogate string
	if err := pool.QueryRow(context.Background(), `
SELECT surrogate::text FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, userID).Scan(&surrogate); err != nil {
		t.Fatalf("the surrogate of %s: %v", userID, err)
	}
	return surrogate
}

const (
	e2eConversationRoute = "/{projectID}/conversations/{conversationID}"
	e2eAttachmentRoute   = "/{projectID}/attachments/{conversationID}/{name}"
)

func TestACrossTenantProbeLandsInTheReachedProjectAndLeavesTheAuditTrailAlone(t *testing.T) {
	pool := newCorpusPool(t)
	conversationOfB, attachmentConversationOfB := uuid.NewString(), uuid.NewString()
	seedTwoProjects(t, pool, conversationOfB, attachmentConversationOfB)
	trailCount, trailRows := auditTrail(t, pool)
	// The converted database holds rows of its own (the project records it was
	// built with); the two this test seeded are the `api` events of its routes.
	var seeded int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM centry.audit_events WHERE event_type = 'api' AND http_route IN ('/api/v2/x', '/api/v2/y')`).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	if seeded != 2 {
		t.Fatalf("the seeded audit trail holds %d of the test's rows, want 2 (%d rows in all)", seeded, trailCount)
	}

	// The handler's queries are recorded on a pool of their own: the
	// drain's run on the other one, at the same time.
	recorder := &sqlRecorder{}
	tracedConfig := pool.Config().Copy()
	tracedConfig.ConnConfig.Tracer = recorder
	traced, err := pgxpool.NewWithConfig(context.Background(), tracedConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	handler := conversations.NewHandler(repos.NewConversationsRepo(traced)).WithPool(traced)
	router := chi.NewRouter()
	router.Get(e2eConversationRoute, handler.Get)
	router.Get(e2eAttachmentRoute, handler.DownloadAttachment)

	// The production sink over a running buffer, with the router's routes.
	// The ingest clock stands still in the middle of one coalescing window,
	// so the fold asserted below never depends on a window boundary.
	windowClock := securitysignal.WindowStart(time.Now(), time.Minute).Add(30 * time.Second)
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{
		Keys: signaltest.Keys(), Now: func() time.Time { return windowClock },
	})
	routes, err := securitysignal.NewRouteTable(router)
	if err != nil {
		t.Fatal(err)
	}
	ingester.SetRoutes(routes)
	buffer, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: ingester, DB: pool})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	go buffer.Run(runCtx)
	sink := &teeSink{next: securitysignal.AccessRefusalSignals{Buffer: buffer}}
	served := accesssignal.Middleware(sink, nil)(router)

	serve := func(caller objectids.UserID, path string) (*httptest.ResponseRecorder, []string) {
		request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(chatActor(caller.String()))
		response := httptest.NewRecorder()
		recorder.take()
		served.ServeHTTP(response, request)
		return response, recorder.take()
	}
	attachmentOf := func(conversation string) string {
		return "/" + e2eProjectA.String() + "/attachments/" + conversation + "/report.pdf"
	}
	for _, probe := range []struct {
		name           string
		caller         objectids.UserID
		foreign, route string
		entity         string
		unknown        string
	}{
		{"B's conversation", e2eProber, "/" + e2eProjectA.String() + "/conversations/" + conversationOfB, e2eConversationRoute,
			conversationOfB, "/" + e2eProjectA.String() + "/conversations/" + uuid.NewString()},
		{"an attachment of B, by the same caller", e2eProber, attachmentOf(attachmentConversationOfB), e2eAttachmentRoute,
			attachmentConversationOfB, attachmentOf(uuid.NewString())},
		{"an attachment of B, by another caller", e2eFetcher, attachmentOf(attachmentConversationOfB), e2eAttachmentRoute,
			attachmentConversationOfB, attachmentOf(uuid.NewString())},
	} {
		t.Run(probe.name, func(t *testing.T) {
			unknown, unknownSQL := serve(probe.caller, probe.unknown)
			before := len(sink.taken())
			foreign, foreignSQL := serve(probe.caller, probe.foreign)
			if foreign.Code != http.StatusNotFound || unknown.Code != http.StatusNotFound ||
				!bytes.Equal(foreign.Body.Bytes(), unknown.Body.Bytes()) {
				t.Fatalf("foreign %d %q vs unknown %d %q: the answers must be the same 404",
					foreign.Code, foreign.Body, unknown.Code, unknown.Body)
			}
			if len(foreignSQL) == 0 || len(foreignSQL) != len(unknownSQL) {
				t.Fatalf("the foreign request ran %d queries, the unknown one %d", len(foreignSQL), len(unknownSQL))
			}
			for n := range foreignSQL {
				if foreignSQL[n] != unknownSQL[n] {
					t.Fatalf("query %d differs:\n%s\nvs\n%s", n, foreignSQL[n], unknownSQL[n])
				}
				if strings.Contains(foreignSQL[n], "run_step_heads") {
					t.Fatalf("the request looked the owner up: %s", foreignSQL[n])
				}
			}
			candidates := sink.taken()[before:]
			if len(candidates) != 1 || candidates[0].Kind != accesssignal.KindCrossTenant || candidates[0].UserGUID != probe.caller ||
				candidates[0].EntityKind != accesssignal.EntityConversation || candidates[0].EntityID != probe.entity ||
				candidates[0].Route != probe.route {
				t.Fatalf("candidates = %+v, want one for %s on %s", candidates, probe.entity, probe.route)
			}
		})
	}

	// The first drain stores its rows before the repeat is served, so the
	// row the repeat folds into is always the conversation request's.
	shutdown, stopShutdown := context.WithTimeout(context.Background(), 30*time.Second)
	defer stopShutdown()
	if err := buffer.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	if got := crossTenantRows(t, pool); len(got) != 3 {
		t.Fatalf("the first drain stored %+v, want three rows", got)
	}

	// The same entity again, from another replica (a buffer with no memory
	// of the first candidate): the prober asks for a file of the conversation
	// it already reached. It is the same foreign item, so its signal folds
	// into that item's row and is counted there.
	replica, err := securitysignal.NewBuffer(securitysignal.BufferConfig{Ingester: ingester, DB: pool})
	if err != nil {
		t.Fatal(err)
	}
	go replica.Run(runCtx)
	repeat := httptest.NewRequest(http.MethodGet, attachmentOf(conversationOfB), nil).
		WithContext(chatActor(e2eProber.String()))
	response := httptest.NewRecorder()
	accesssignal.Middleware(securitysignal.AccessRefusalSignals{Buffer: replica}, nil)(router).ServeHTTP(response, repeat)
	if response.Code != http.StatusNotFound {
		t.Fatalf("the repeat answered %d, want 404", response.Code)
	}

	// The drains check each candidate and store what is evidence: nothing
	// for the ids that exist nowhere, one row per foreign item and caller in
	// B's partition.
	if err := replica.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	prober, fetcher := surrogateOf(t, pool, e2eProber), surrogateOf(t, pool, e2eFetcher)
	partitionB := e2eProjectB.String()
	// Two foreign items of one caller inside one window are two rows
	// (taxonomy 1.18.0: the entity is in the dedup key); the same item twice
	// is one row with the repeat counted on it.
	want := map[string]crossTenantRow{
		prober + " " + conversationOfB: {partition: partitionB, actorType: "user", actorID: prober, api: e2eConversationRoute,
			entity: "conversation:" + conversationOfB, folded: 1},
		prober + " " + attachmentConversationOfB: {partition: partitionB, actorType: "user", actorID: prober, api: e2eAttachmentRoute,
			entity: "conversation:" + attachmentConversationOfB},
		fetcher + " " + attachmentConversationOfB: {partition: partitionB, actorType: "user", actorID: fetcher, api: e2eAttachmentRoute,
			entity: "conversation:" + attachmentConversationOfB},
	}
	got := crossTenantRows(t, pool)
	if len(got) != len(want) {
		t.Fatalf("access.cross_tenant rows = %+v, want %+v", got, want)
	}
	for _, row := range got {
		key := row.actorID + " " + strings.TrimPrefix(row.entity, "conversation:")
		if row != want[key] {
			t.Fatalf("row %+v, want %+v", row, want[key])
		}
		delete(want, key)
	}
	for _, surrogate := range []string{prober, fetcher} {
		if surrogate == "" || surrogate == e2eProber.String() || surrogate == e2eFetcher.String() {
			t.Fatalf("surrogate %q: a row must name its caller by a surrogate, never by the user id", surrogate)
		}
	}

	// The audit trail is what it was: no row added, none changed.
	afterCount, afterRows := auditTrail(t, pool)
	if afterCount != trailCount || afterRows != trailRows {
		t.Fatalf("the audit trail changed:\nbefore (%d) %s\nafter (%d) %s", trailCount, trailRows, afterCount, afterRows)
	}
}

// teeSink keeps each refusal and hands it on.
type teeSink struct {
	mu   sync.Mutex
	got  []accesssignal.Refusal
	next accesssignal.Sink
}

func (s *teeSink) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	s.got = append(s.got, r)
	s.mu.Unlock()
	s.next.AccessRefused(r)
}

func (s *teeSink) taken() []accesssignal.Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]accesssignal.Refusal(nil), s.got...)
}
