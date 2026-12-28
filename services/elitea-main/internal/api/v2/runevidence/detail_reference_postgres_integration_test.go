package runevidence

// The console's evidence link end to end (ADR-0058 E5.4b, issue 2669)
// against a REAL PostgreSQL: the signal detail of the real security read
// API mints its evidence reference only for a caller who holds
// runs.evidence.read (the real legacyrbac resolver over the built-in
// Security auditor role, administration mode), and the reference it mints
// resolves through the real central route only with a reason. A
// view-only caller gets no reference. Runs when ELITEA_TEST_DATABASE_URL is
// set; skips otherwise.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// seedViewOnlyPerson is a person whose one administration role holds
// security.signals.view and nothing else.
func seedViewOnlyPerson(t *testing.T, w *referenceWorld) objectids.UserID {
	t.Helper()
	var role objectids.RoleID
	if err := w.pool.QueryRow(t.Context(), `
INSERT INTO public.auth_core__role (name, mode) VALUES ('signals_view_only_it', 'administration') RETURNING id`).Scan(&role); err != nil {
		t.Fatalf("seed a role: %v", err)
	}
	if _, err := w.pool.Exec(t.Context(), `
INSERT INTO public.auth_core__role_permission (role_id, permission) VALUES ($1, $2)`, role, security.PermissionView); err != nil {
		t.Fatalf("grant the view: %v", err)
	}
	person := seedReferencePerson(t, w.pool, "")
	if _, err := w.pool.Exec(t.Context(), `INSERT INTO public.auth_core__user_role (user_id, role_id) VALUES ($1, $2)`, person, role); err != nil {
		t.Fatalf("give the role: %v", err)
	}
	return person
}

func signalEventID(t *testing.T, w *referenceWorld, id int64) string {
	t.Helper()
	var event string
	if err := w.pool.QueryRow(t.Context(), `SELECT event_id::text FROM elitea_runtime.security_signals WHERE id = $1`, id).Scan(&event); err != nil {
		t.Fatal(err)
	}
	return event
}

// detailAs reads the central detail of eventID as userID and answers its
// evidence reference.
func detailAs(t *testing.T, h *security.Handler, userID objectids.UserID, eventID string) string {
	t.Helper()
	router := chi.NewRouter()
	router.Get("/console"+security.AdminDetailPath, h.AdminDetail)
	request := httptest.NewRequest(http.MethodGet, "/console/security_signals/"+eventID, nil)
	id := userID.String()
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("detail: %d %s", recorder.Code, recorder.Body)
	}
	var detail security.SignalDetail
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Signal.Evidence == nil {
		return ""
	}
	return detail.Signal.Evidence.Ref
}

func TestTheDetailReferenceResolvesOnlyForAnEvidenceReaderWithAReason(t *testing.T) {
	w := newReferenceWorld(t)
	viewer := seedViewOnlyPerson(t, w)
	resolver := legacyrbac.NewPostgresResolver(w.pool)
	read := security.HoldsCentral(middleware.HoldsPermissionIn(resolver, auth.PermissionModeAdministration, security.PermissionEvidenceRead))
	project := security.HoldsInProject(middleware.HoldsPermissionIn(resolver, auth.PermissionModeDefault, security.PermissionEvidenceRead))
	details := security.NewHandler(security.NewPostgresStore(w.pool)).WithEvidenceReferences(security.EvidenceReferences{
		Signer: w.keys, Steps: securitysignal.PostgresStepStatus{DB: w.pool}, CentralRead: read, ProjectRead: project,
	})
	event := signalEventID(t, w, w.signalA)

	if ref := detailAs(t, details, viewer, event); ref != "" {
		t.Fatal("a view-only caller got a reference")
	}
	token := detailAs(t, details, w.auditor, event)
	if token == "" {
		t.Fatal("the Security auditor got no reference")
	}

	resolve := w.handler(ReferenceStores{Steps: w.steps, Ledger: w.pool}, &countingBuffer{})
	if got := resolveAs(t, resolve, w.auditor, requestBody(t, token, "")); got.Code != http.StatusBadRequest {
		t.Fatalf("no reason: %d %s", got.Code, got.Body)
	}
	got := resolveAs(t, resolve, w.auditor, requestBody(t, token, ReasonIncidentInvestigation))
	if got.Code != http.StatusOK {
		t.Fatalf("with a reason: %d %s", got.Code, got.Body)
	}
	answer := decode[ReferenceContent](t, got)
	if answer.Content.Content == nil || *answer.Content.Content != w.stepABody || answer.StepID != w.stepA.String() {
		t.Fatalf("answer %+v", answer)
	}
	// That one read is the auditor's. A view-only caller never reaches the
	// resolve handler with the auditor's reference: the central route is
	// mounted behind runs.evidence.read, and TestEvidenceReferenceRoutesAnswerTheirGates
	// (internal/api) holds that security.signals.view alone answers 403 there.
	if n := w.count(t, countAccessRows); n != 1 {
		t.Fatalf("%d access rows, want 1", n)
	}

	// Expired content: still a reference, and it resolves to the expiry.
	if err := pgx.BeginFunc(context.Background(), w.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `
UPDATE elitea_runtime.run_steps SET content_expired_at = clock_timestamp(), content_expired_policy = 'step_content'
 WHERE step_id = $1`, w.stepA)
		return err
	}); err != nil {
		t.Fatalf("expire the step: %v", err)
	}
	expired := detailAs(t, details, w.auditor, event)
	if expired == "" {
		t.Fatal("expired content got no reference")
	}
	got = resolveAs(t, resolve, w.auditor, requestBody(t, expired, ReasonRoutineReview))
	if got.Code != http.StatusOK {
		t.Fatalf("expired: %d %s", got.Code, got.Body)
	}
	if answer := decode[ReferenceContent](t, got); answer.Status != "expired" || answer.Content.Content != nil {
		t.Fatalf("expired answer %+v", answer)
	}
}
