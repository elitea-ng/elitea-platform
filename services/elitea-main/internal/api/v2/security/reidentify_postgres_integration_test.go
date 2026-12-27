package security_test

// Re-identification against PostgreSQL (ADR-0058 E7.3, issue 2431), over a
// database built from the whole migration history. A signal is ingested
// with a person actor and a person target; the route resolves each with a
// reason and writes one chained ai.elitea.security.v1.subject.reidentified
// event per attempt, a miss included, before the answer. An erasure-pending person resolves
// only with legal_hold naming an active `user` hold on them: any other
// reason, a released hold and another person's hold are refused with one
// body. An erased person resolves to nobody for every reason. An attempt
// that cannot be audited is refused. Neither the person nor the reason text
// reaches a signal row. Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// reidentifyResolver is the caller of every request.
const reidentifyResolver = "00000000-0000-0000-0000-000000000005"

func createPerson(t *testing.T, pool *pgxpool.Pool, email, name string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $2) RETURNING id`, email, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func placeUserHold(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) objectids.ObjectID {
	t.Helper()
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by)
VALUES ('user', $1, 'matter 17', '00000000-0000-0000-0000-000000000001') RETURNING id`, userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// ingestNaming stores one signal whose actor is actor (subject) and whose
// target is target, and returns its event id.
func ingestNaming(t *testing.T, pool *pgxpool.Pool, actor objectids.UserID, target objectids.UserID) string {
	t.Helper()
	ctx := context.Background()
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Now: time.Now})
	in := securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](7),
		Actor: securitysignal.InputActor{Type: "user", UserID: actor, Role: "subject"},
		Type:  securitysignal.TypeAdminMembershipGranted, Disposition: securitysignal.DispositionObserved,
		AttributeValue: securitysignal.RatingDefault, TargetUserID: target,
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := ing.Ingest(ctx, tx, in)
		return err
	}); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	return in.EventID
}

type reidentifyCase struct {
	signal, role, reason string
	hold                 objectids.ObjectID
}

func (c reidentifyCase) body() string {
	b := `{"signal_id":"` + c.signal + `","role":"` + c.role + `","reason_code":"` + c.reason + `"`
	if c.hold.Valid() {
		b += `,"hold_id":"` + c.hold.String() + `"`
	}
	return b + "}"
}

func reidentifyRouter(t *testing.T, pool *pgxpool.Pool, appender securityaudit.Appender) chi.Router {
	t.Helper()
	store, err := security.NewReidentifyPostgresStore(pool, appender)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Post("/console"+security.AdminReidentifyPath, security.NewReidentifyHandler(store).Reidentify)
	return r
}

func reidentify(t *testing.T, r http.Handler, c reidentifyCase) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: reidentifyResolver, UserID: reidentifyResolver})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/console"+security.AdminReidentifyPath, strings.NewReader(c.body()))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

type auditRow struct {
	Data struct {
		Action       string   `json:"action"`
		Effect       string   `json:"effect"`
		Reasons      []string `json:"reasons"`
		PrincipalRef string   `json:"principal_ref"`
		ResourceType string   `json:"resource_type"`
		ResourceID   string   `json:"resource_id"`
	} `json:"data"`
}

func reidentifyEvents(t *testing.T, pool *pgxpool.Pool) []auditRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event::text FROM elitea_runtime.security_audit_outbox
 WHERE event_type = $1 ORDER BY seq`, string(securityaudit.TypeSubjectReidentified))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		var row auditRow
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			t.Fatalf("decode %s: %v", text, err)
		}
		out = append(out, row)
	}
	return out
}

func TestReidentifyResolvesWithAReasonAndAuditsEachAttempt(t *testing.T) {
	pool := newCorpusPool(t)
	actor := createPerson(t, pool, "reid-actor@autotest.local", "Reid Actor")
	target := createPerson(t, pool, "reid-target@autotest.local", "Reid Target")
	signal := ingestNaming(t, pool, actor, target)
	r := reidentifyRouter(t, pool, nil)

	rec := reidentify(t, r, reidentifyCase{signal: signal, role: security.RoleActor, reason: "incident_investigation"})
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("actor: %d %q %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	var answer security.ReidentifyAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Outcome != security.OutcomeResolved || answer.Person == nil || answer.Person.UserID != actor ||
		answer.Person.Email == nil || *answer.Person.Email != "reid-actor@autotest.local" {
		t.Fatalf("actor answer %+v", answer)
	}
	if rec := reidentify(t, r, reidentifyCase{signal: signal, role: security.RoleAffected, reason: "user_report"}); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "reid-target@autotest.local") {
		t.Fatalf("affected: %d %s", rec.Code, rec.Body.String())
	}
	// A live person with a legal_hold reason: the hold must name them.
	hold := placeUserHold(t, pool, actor)
	if rec := reidentify(t, r, reidentifyCase{signal: signal, role: security.RoleActor, reason: security.ReasonLegalHold, hold: hold}); rec.Code != http.StatusOK {
		t.Fatalf("live person with their hold: %d %s", rec.Code, rec.Body.String())
	}
	if rec := reidentify(t, r, reidentifyCase{signal: signal, role: security.RoleAffected, reason: security.ReasonLegalHold, hold: hold}); rec.Code != http.StatusForbidden {
		t.Fatalf("live person with another person's hold: %d %s", rec.Code, rec.Body.String())
	}
	// The signal names no author: 404, audited as not_found.
	if rec := reidentify(t, r, reidentifyCase{signal: signal, role: security.RoleAuthor, reason: "other"}); rec.Code != http.StatusNotFound {
		t.Fatalf("author: %d", rec.Code)
	}

	events := reidentifyEvents(t, pool)
	if len(events) != 5 {
		t.Fatalf("%d audit events, want one per attempt (5)", len(events))
	}
	first := events[0].Data
	if first.Action != security.ActionReidentifyResolve || first.Effect != "allow" || first.PrincipalRef != "user:"+reidentifyResolver ||
		first.ResourceType != "security_signal" ||
		strings.Join(first.Reasons, " ") != "reason:incident_investigation role:actor outcome:resolved" {
		t.Fatalf("first event %+v", first)
	}
	if got := events[2].Data.Reasons; strings.Join(got, " ") != "reason:legal_hold hold:"+hold.String()+" role:actor outcome:resolved" {
		t.Fatalf("hold event reasons %v", got)
	}
	if events[3].Data.Effect != "deny" {
		t.Fatalf("a refused attempt is audited as %s", events[3].Data.Effect)
	}
	if last := events[4].Data; last.Effect != "deny" || !strings.HasSuffix(strings.Join(last.Reasons, " "), "outcome:not_found") {
		t.Fatalf("the miss is audited as %+v", last)
	}
	signalsNameNobody(t, pool)

	// An attempt that cannot be audited is refused and names nobody.
	failing := reidentifyRouter(t, pool, securityaudit.FailingAppender{Err: errors.New("outbox down")})
	if rec := reidentify(t, failing, reidentifyCase{signal: signal, role: security.RoleActor, reason: "other"}); rec.Code != http.StatusServiceUnavailable ||
		strings.Contains(rec.Body.String(), "reid-actor") {
		t.Fatalf("unaudited: %d %s", rec.Code, rec.Body.String())
	}
	if n := len(reidentifyEvents(t, pool)); n != 5 {
		t.Fatalf("a refused unaudited attempt left an event: %d", n)
	}
}

func TestReidentifyAnErasurePendingPersonOnlyForTheirActiveHold(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	held := createPerson(t, pool, "reid-held@autotest.local", "Reid Held")
	other := createPerson(t, pool, "reid-other@autotest.local", "Reid Other")
	signal := ingestNaming(t, pool, held, other)
	hold := placeUserHold(t, pool, held)
	otherHold := placeUserHold(t, pool, other)
	released := placeUserHold(t, pool, held)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001' WHERE id = $1`, released); err != nil {
		t.Fatal(err)
	}
	// The person is deleted while the hold is active: the mapping is kept,
	// erasure-pending (E0.7d1).
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, held); err != nil {
		t.Fatal(err)
	}
	r := reidentifyRouter(t, pool, nil)

	ok := reidentify(t, r, reidentifyCase{signal: signal, role: security.RoleActor, reason: security.ReasonLegalHold, hold: hold})
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), `"user_id":"`+held.String()+`"`) {
		t.Fatalf("the active hold: %d %s", ok.Code, ok.Body.String())
	}
	var refusals []string
	for name, c := range map[string]reidentifyCase{
		"incident_investigation": {signal: signal, role: security.RoleActor, reason: "incident_investigation"},
		"legal_request":          {signal: signal, role: security.RoleActor, reason: "legal_request"},
		"other":                  {signal: signal, role: security.RoleActor, reason: "other"},
		"released hold":          {signal: signal, role: security.RoleActor, reason: security.ReasonLegalHold, hold: released},
		"another person's hold":  {signal: signal, role: security.RoleActor, reason: security.ReasonLegalHold, hold: otherHold},
		"unknown hold":           {signal: signal, role: security.RoleActor, reason: security.ReasonLegalHold, hold: objectids.ObjectIDFromTestNumber(999999)},
	} {
		rec := reidentify(t, r, c)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s, want 403", name, rec.Code, rec.Body.String())
		}
		refusals = append(refusals, rec.Body.String())
	}
	for _, body := range refusals {
		if body != refusals[0] {
			t.Fatalf("refused reasons answer different bodies: %q", refusals)
		}
	}
	events := reidentifyEvents(t, pool)
	if len(events) != 7 {
		t.Fatalf("%d audit events, want 7", len(events))
	}
	signalsNameNobody(t, pool)
}

func TestReidentifyAnErasedPersonResolvesToNobody(t *testing.T) {
	pool := newCorpusPool(t)
	ctx := context.Background()
	gone := createPerson(t, pool, "reid-gone@autotest.local", "Reid Gone")
	other := createPerson(t, pool, "reid-stays@autotest.local", "Reid Stays")
	signal := ingestNaming(t, pool, gone, other)
	hold := placeUserHold(t, pool, other)
	// Erasure deletes the mapping row (E0.7d).
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	r := reidentifyRouter(t, pool, nil)
	for _, c := range []reidentifyCase{
		{reason: "incident_investigation"}, {reason: "user_report"}, {reason: "legal_request"},
		{reason: "routine_review"}, {reason: "other"}, {reason: security.ReasonLegalHold, hold: hold},
	} {
		c.signal, c.role = signal, security.RoleActor
		rec := reidentify(t, r, c)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"erased"`) ||
			!strings.Contains(rec.Body.String(), `"person":null`) || strings.Contains(rec.Body.String(), "reid-gone") {
			t.Fatalf("%s: %d %s", c.reason, rec.Code, rec.Body.String())
		}
	}
	for _, e := range reidentifyEvents(t, pool) {
		if !strings.Contains(strings.Join(e.Data.Reasons, " "), "outcome:erased") {
			t.Fatalf("erased attempt audited as %v", e.Data.Reasons)
		}
	}
}

// signalsNameNobody walks every stored signal: none holds a resolved
// person's e-mail, name or user id, nor a reason as text.
func signalsNameNobody(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT convert_from(canonical, 'UTF8') FROM elitea_runtime.security_signals`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := json.Unmarshal([]byte(text), &doc); err != nil {
			t.Fatal(err)
		}
		walkJSON(t, doc)
	}
}

func walkJSON(t *testing.T, v any) {
	t.Helper()
	switch v := v.(type) {
	case map[string]any:
		for _, child := range v {
			walkJSON(t, child)
		}
	case []any:
		for _, child := range v {
			walkJSON(t, child)
		}
	case string:
		for _, never := range []string{"@autotest.local", "Reid ", "incident_investigation", "legal_hold", "user_report"} {
			if strings.Contains(v, never) {
				t.Fatalf("a stored signal holds %q", v)
			}
		}
	}
}
