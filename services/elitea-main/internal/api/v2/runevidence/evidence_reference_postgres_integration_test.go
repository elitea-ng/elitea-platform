package runevidence

// The evidence reference resolve routes (ADR-0058 E7.1b, issue 2682) against
// a REAL PostgreSQL built from the ledgered migration corpus: the ledger row
// is appended by the real appender, the steps are run_steps rows, the
// central view is the real legacyrbac resolver over the built-in Security
// auditor role, and the audit is the real transaction (centry.audit_events
// plus the chained security audit outbox). Runs when ELITEA_TEST_DATABASE_URL
// is set; skips otherwise.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// referenceWorld is one database with run exec-ref of project 3: step A
// with a signal on its inputs, step B of the same run with no signal, and
// a signal of project 5.
type referenceWorld struct {
	pool      *pgxpool.Pool
	steps     *repos.RunSteps
	content   fakeContent
	keys      *refKeys
	signalA   int64
	signalP5  int64
	stepA     uuid.UUID
	stepB     uuid.UUID
	auditor   objectids.UserID
	member    objectids.UserID
	stepABody string
}

// referenceProject is the project of test number n in the shape of a stored
// project, a version 4 GUID: the audit event of a read refuses any other
// project (securityaudit validates project_guid), as it does in production.
func referenceProject(n int64) objectids.ProjectID {
	id, err := objectids.ParseProjectID(fmt.Sprintf("00000000-0000-4000-8000-%012d", n))
	if err != nil {
		panic(err)
	}
	return id
}

// referenceProjectTarget is the project route of project 3 in that shape.
const referenceProjectTarget = "/evidence_references/prompt_lib/00000000-0000-4000-8000-000000000003/resolve"

func seedReferenceStep(t *testing.T, pool *pgxpool.Pool, content fakeContent, project int64, run string, seq int, body string) uuid.UUID {
	t.Helper()
	step := uuid.New()
	key := "runs/" + run + "/" + step.String() + "/inputs"
	digest := sha256.Sum256([]byte(body))
	if _, err := pool.Exec(t.Context(), `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_guid, kind, actor, started_at, ended_at,
                                      inputs_digest, inputs_size, inputs_original_size, inputs_truncated, inputs_filtered,
                                      inputs_media_type, inputs_object_key, prev_hash, hash)
VALUES ($1, $2, $3, 1, $4, 'tool_call', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', clock_timestamp(), clock_timestamp(),
        $5, $6, $6, false, false, 'application/json', $7,
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`,
		run, seq, step, referenceProject(project), digest[:], len(body), key); err != nil {
		t.Fatalf("seed a step: %v", err)
	}
	// The status read and the resolver find a run through its head, which names
	// the project (a run has one head, whatever its number of steps).
	if _, err := pool.Exec(t.Context(), `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id) VALUES ($1, $2)
ON CONFLICT DO NOTHING`, run, referenceProject(project)); err != nil {
		t.Fatalf("seed a run head: %v", err)
	}
	content[key] = []byte(body)
	return step
}

// appendStepSignal appends a signal of project naming the inputs of step in
// run, and returns its ledger row id.
func appendStepSignal(t *testing.T, pool *pgxpool.Pool, project int64, run string, step uuid.UUID) int64 {
	t.Helper()
	part, start, end := 0, 0, 4
	e := securitysignal.Entry{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: referenceProject(project),
		Actor:       securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
		Correlation: &securitysignal.Correlation{CorrelationID: run},
		Signal: securitysignal.Signal{Type: "content.prompt_injection", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content",
			Severity: securitysignal.SeverityHigh, Disposition: securitysignal.DispositionBlocked,
			Locator: &securitysignal.SignalLocator{StepRef: step.String() + ":" + securitysignal.SideInputs, PartIndex: &part, ByteStart: &start, ByteEnd: &end}},
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppender(nil).Append(t.Context(), tx, e)
		return err
	}); err != nil {
		t.Fatalf("append a signal: %v", err)
	}
	var id int64
	if err := pool.QueryRow(t.Context(), `SELECT id FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, e.EventID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedReferencePerson(t *testing.T, pool *pgxpool.Pool, role string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Reference test') RETURNING id`,
		"reference-"+uuid.NewString()+"@autotest.local").Scan(&id); err != nil {
		t.Fatalf("seed a person: %v", err)
	}
	if role != "" {
		if tag, err := pool.Exec(t.Context(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, id, role); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("give %s: %v", role, err)
		}
	}
	return id
}

func newReferenceWorld(t *testing.T) *referenceWorld {
	t.Helper()
	pool := newNoticesPool(t)
	steps, err := repos.ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	w := &referenceWorld{pool: pool, steps: steps, content: fakeContent{}, keys: newRefKeys(t), stepABody: `{"tool_result":"step A only"}`}
	w.stepA = seedReferenceStep(t, pool, w.content, 3, "exec-ref", 1, w.stepABody)
	w.stepB = seedReferenceStep(t, pool, w.content, 3, "exec-ref", 2, `{"tool_result":"step B, no signal"}`)
	w.signalA = appendStepSignal(t, pool, 3, "exec-ref", w.stepA)
	p5 := seedReferenceStep(t, pool, w.content, 5, "exec-p5", 1, `{"tool_result":"project five"}`)
	w.signalP5 = appendStepSignal(t, pool, 5, "exec-p5", p5)
	w.auditor = seedReferencePerson(t, pool, adminaccess.RoleSecurityAuditor)
	w.member = seedReferencePerson(t, pool, "")
	return w
}

func (w *referenceWorld) handler(audit ReferenceStore, signals SignalBuffer) *ReferenceHandler {
	resolver := legacyrbac.NewPostgresResolver(w.pool)
	return NewReferenceHandler(ReferenceConfig{Store: audit, Content: w.content, Keys: w.keys,
		View: SignalView(resolver, resolver), Signals: signals})
}

func (w *referenceWorld) mint(t *testing.T, signal int64, run string, step uuid.UUID, side string, at time.Time) string {
	t.Helper()
	token, err := securitysignal.ReferenceCodec{Signer: w.keys}.Mint(signal, run, step, side, at)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// resolveAs serves one central resolve as userID with a browser session.
func resolveAs(t *testing.T, h *ReferenceHandler, userID objectids.UserID, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Post(CentralReferencePath, h.ResolveCentral)
	request := httptest.NewRequest(http.MethodPost, centralTarget, strings.NewReader(body))
	id := userID.String()
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func (w *referenceWorld) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const (
	countAccessRows  = `SELECT count(*) FROM centry.audit_events WHERE action = 'POST resolve evidence reference'`
	countReadEvents  = `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1`
	countReasonEvent = `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event_type = $1 AND event::text LIKE '%reason:' || $2 || '%'`
)

// A Security auditor with no project row resolves a reference through the
// central route with a reason; each accepted read writes one access row,
// one chained evidence read event and raises one access.evidence_read.
func TestAuditorResolvesThroughTheCentralRoute(t *testing.T) {
	w := newReferenceWorld(t)
	signals := &countingBuffer{}
	h := w.handler(ReferenceStores{Steps: w.steps, Ledger: w.pool}, signals)
	token := w.mint(t, w.signalA, "exec-ref", w.stepA, securitysignal.SideInputs, time.Now())

	if got := resolveAs(t, h, w.auditor, requestBody(t, token, "")); got.Code != http.StatusBadRequest {
		t.Fatalf("no reason: %d %s", got.Code, got.Body)
	}
	for i := range 2 {
		got := resolveAs(t, h, w.auditor, requestBody(t, token, ReasonIncidentInvestigation))
		if got.Code != http.StatusOK {
			t.Fatalf("read %d: %d %s", i, got.Code, got.Body)
		}
		answer := decode[ReferenceContent](t, got)
		if answer.Content.Content == nil || *answer.Content.Content != w.stepABody || answer.StepID != w.stepA.String() {
			t.Fatalf("answer %+v", answer)
		}
	}
	if n := w.count(t, countAccessRows); n != 2 {
		t.Fatalf("%d access rows, want 2", n)
	}
	if n := w.count(t, countReadEvents, string(securityaudit.TypeEvidenceRead)); n != 2 {
		t.Fatalf("%d evidence read events, want 2", n)
	}
	if n := w.count(t, countReasonEvent, string(securityaudit.TypeEvidenceRead), ReasonIncidentInvestigation); n != 2 {
		t.Fatalf("%d events carry the reason, want 2", n)
	}
	if len(signals.inputs) != 2 || signals.inputs[0].Type != securitysignal.TypeEvidenceRead {
		t.Fatalf("signals %+v", signals.inputs)
	}
	// The event holds no content.
	if n := w.count(t, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%step A only%'`); n != 0 {
		t.Fatal("the audit event holds the content")
	}
}

// Step B of the same run (no signal carries it), a changed byte, an expired
// token, a signal of a project the caller may not view, and a person with
// no signal view: each refused, nothing read, nothing audited.
func TestCentralRouteRefusesWhatNoSignalCarries(t *testing.T) {
	w := newReferenceWorld(t)
	signals := &countingBuffer{}
	h := w.handler(ReferenceStores{Steps: w.steps, Ledger: w.pool}, signals)
	good := w.mint(t, w.signalA, "exec-ref", w.stepA, securitysignal.SideInputs, time.Now())
	changed := []byte(good)
	changed[len(changed)/2] ^= 1
	cases := []struct {
		name  string
		user  objectids.UserID
		token string
	}{
		{"step B of the same run", w.auditor, w.mint(t, w.signalA, "exec-ref", w.stepB, securitysignal.SideInputs, time.Now())},
		{"another run", w.auditor, w.mint(t, w.signalA, "exec-p5", w.stepA, securitysignal.SideInputs, time.Now())},
		{"a changed byte", w.auditor, string(changed)},
		{"expired", w.auditor, w.mint(t, w.signalA, "exec-ref", w.stepA, securitysignal.SideInputs, time.Now().Add(-securitysignal.ReferenceTTL-time.Minute))},
		{"a caller with no signal view", w.member, good},
	}
	for _, c := range cases {
		got := resolveAs(t, h, c.user, requestBody(t, c.token, ReasonRoutineReview))
		if got.Code != http.StatusNotFound || strings.Contains(got.Body.String(), "tool_result") {
			t.Errorf("%s: %d %s", c.name, got.Code, got.Body)
		}
	}
	if n := w.count(t, countAccessRows); n != 0 {
		t.Fatalf("%d refused reads were audited", n)
	}
	if len(signals.inputs) != 0 {
		t.Fatal("a refused read raised a signal")
	}
}

// The project route: a signal of another project is refused on this
// project's path, whatever the token.
func TestProjectRouteKeepsToItsProject(t *testing.T) {
	w := newReferenceWorld(t)
	h := w.handler(ReferenceStores{Steps: w.steps, Ledger: w.pool}, nil)
	router := chi.NewRouter()
	router.Post(ProjectReferencePath, h.ResolveProject)
	serveProject := func(token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, referenceProjectTarget, strings.NewReader(requestBody(t, token, "")))
		request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	if got := serveProject(w.mint(t, w.signalP5, "exec-p5", uuid.New(), securitysignal.SideInputs, time.Now())); got.Code != http.StatusNotFound {
		t.Fatalf("another project's signal: %d", got.Code)
	}
	if got := serveProject(w.mint(t, w.signalA, "exec-ref", w.stepA, securitysignal.SideInputs, time.Now())); got.Code != http.StatusOK {
		t.Fatalf("own project's signal: %d %s", got.Code, got.Body)
	}
	if n := w.count(t, countAccessRows); n != 1 {
		t.Fatalf("%d access rows, want 1", n)
	}
	if n := w.count(t, countReadEvents, string(securityaudit.TypeEvidenceRead)); n != 0 {
		t.Fatalf("a project read wrote %d central evidence read events", n)
	}
	// A reason stated on the project route is kept in its access row.
	request := httptest.NewRequest(http.MethodPost, referenceProjectTarget, strings.NewReader(requestBody(t, w.mint(t, w.signalA, "exec-ref", w.stepA, securitysignal.SideInputs, time.Now()), ReasonLegalRequest)))
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("with a reason: %d %s", recorder.Code, recorder.Body)
	}
	if n := w.count(t, countAccessRows+` AND entity_name = $1`, "reason:legal_request exec-ref/"+w.stepA.String()+"/inputs"); n != 1 {
		t.Fatalf("%d access rows keep the project reason, want 1", n)
	}
}

// failingAudit is the real store whose audit transaction fails.
type failingAudit struct{ ReferenceStores }

func (failingAudit) RecordReferenceRead(context.Context, repos.ReferenceRead) error {
	return context.DeadlineExceeded
}

// A read the audit store cannot record is refused, with no content.
func TestCentralReadThatCannotBeAuditedIsRefused(t *testing.T) {
	w := newReferenceWorld(t)
	signals := &countingBuffer{}
	h := w.handler(failingAudit{ReferenceStores{Steps: w.steps, Ledger: w.pool}}, signals)
	got := resolveAs(t, h, w.auditor, requestBody(t, w.mint(t, w.signalA, "exec-ref", w.stepA, securitysignal.SideInputs, time.Now()), ReasonUserReport))
	if got.Code != http.StatusServiceUnavailable || strings.Contains(got.Body.String(), "step A only") {
		t.Fatalf("%d %s", got.Code, got.Body)
	}
	if len(signals.inputs) != 0 {
		t.Fatal("an unaudited read raised a signal")
	}
}
