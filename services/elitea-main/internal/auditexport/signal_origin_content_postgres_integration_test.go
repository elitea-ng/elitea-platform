package auditexport

// Two exit gaps of ADR-0058 E7 (issue 3661), through the real signal relay
// and PostgreSQL:
//
//   - a signal a client assembled or a desktop attested never carries a
//     reference or an excerpt, even when its locator names a step that IS
//     stored for its run and project; the same fixture with origin server
//     carries both (the positive control);
//   - the reference a webhook received in its body resolves, as that exact
//     string, through the central route as a Security auditor with a
//     reason, to the referenced part only, with one access row.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// appendOriginSignal appends a signal of project 3 of signalType and origin
// whose locator names [start, end) of stepRef in run, and returns its event
// id.
func appendOriginSignal(t *testing.T, pool *pgxpool.Pool, signalType, origin, run, stepRef string, start, end int) string {
	t.Helper()
	part := 0
	e := securitysignal.Entry{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)),
		Actor:       securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
		Correlation: &securitysignal.Correlation{CorrelationID: run},
		Signal: securitysignal.Signal{Type: signalType, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content",
			Severity: securitysignal.SeverityHigh, Disposition: securitysignal.DispositionBlocked, Origin: origin,
			Locator: &securitysignal.SignalLocator{StepRef: stepRef, PartIndex: &part, ByteStart: &start, ByteEnd: &end}},
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppender(nil).Append(context.Background(), tx, e)
		return err
	}); err != nil {
		t.Fatalf("append a %s signal: %v", origin, err)
	}
	return e.EventID
}

// A client or client_attested signal whose locator names a stored step of
// its run and project is exported with no reference and no excerpt, and
// the no_step_content label, to a sink at reference and to a sink at
// excerpt (ceiling and project switch on). The same locator on an origin
// server signal gets both.
func TestClientOriginSignalNeverCarriesStepContent(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`,
		`INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', 'content_level_ceiling', '"excerpt"', now() AT TIME ZONE 'UTC')`,
		`INSERT INTO elitea_runtime.security_signal_project_content (project_id, excerpt_enabled) VALUES (3, true)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	objects := &fakeObjects{objects: map[string][]byte{}}
	atReference := &namedCapture{name: "webhook", events: map[string]Event{}}
	atExcerpt := &namedCapture{name: "otlp", events: map[string]Event{}}
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks: []Sink{atReference, atExcerpt}, BatchSize: 50, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Referencer: &SignalReferencer{Signer: newTestSigner(t)},
		Excerpter:  &SignalExcerpter{Content: objects},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET content_level = CASE name WHEN 'webhook' THEN 'reference' ELSE 'excerpt' END WHERE name IN ('webhook', 'otlp')`); err != nil {
		t.Fatal(err)
	}

	// One stored step of run exec-o, project 3, with the marker in it; every
	// signal below names it.
	const marker = "PLANTED-INJECTION-MARKER"
	content := strings.Repeat("left ", 200) + marker + strings.Repeat(" right", 200)
	at := strings.Index(content, marker)
	step := seedExcerptStep(t, pool, objects, "exec-o", 1, excerptStep{content: []byte(content)})
	stepRef := step.String() + ":" + securitysignal.SideOutputs
	server := appendOriginSignal(t, pool, "content.prompt_injection", securitysignal.OriginServer, "exec-o", stepRef, at, at+len(marker))
	attested := appendOriginSignal(t, pool, "content.prompt_injection", securitysignal.OriginClientAttested, "exec-o", stepRef, at, at+len(marker))
	client := appendOriginSignal(t, pool, "content.jailbreak", securitysignal.OriginClient, "exec-o", stepRef, at, at+len(marker))
	awaitExportable(t, pool)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	// The positive control: the origin server signal names the same stored
	// step and gets a reference at both sinks and the excerpt at excerpt.
	if s := atReference.get(t, server).Signal; refOf(s) == "" || excerptOf(Event{Signal: s}) != "" || len(contentLabels(s)) != 0 {
		t.Fatalf("server signal at reference: ref %q excerpt %q labels %v", refOf(s), excerptOf(Event{Signal: s}), s.Labels)
	}
	if s := atExcerpt.get(t, server).Signal; refOf(s) == "" || !strings.Contains(excerptOf(Event{Signal: s}), marker) || len(contentLabels(s)) != 0 {
		t.Fatalf("server signal at excerpt: ref %q excerpt %q labels %v", refOf(s), excerptOf(Event{Signal: s}), s.Labels)
	}

	want := securitysignal.LabelContentUnavailable + securitysignal.ContentUnavailableNoStepContent
	for name, id := range map[string]string{securitysignal.OriginClientAttested: attested, securitysignal.OriginClient: client} {
		for _, sink := range []*namedCapture{atReference, atExcerpt} {
			s := sink.get(t, id).Signal
			if s.Origin != name {
				t.Fatalf("%s at %s: exported with origin %q", name, sink.name, s.Origin)
			}
			if refOf(s) != "" || excerptOf(Event{Signal: s}) != "" {
				t.Errorf("%s at %s: ref %q excerpt %q", name, sink.name, refOf(s), excerptOf(Event{Signal: s}))
			}
			if labels := contentLabels(s); len(labels) != 1 || labels[0] != want {
				t.Errorf("%s at %s: labels %v, want %s", name, sink.name, s.Labels, want)
			}
		}
	}
}

// payloadReceiver keeps the bodies a webhook POSTed.
type payloadReceiver struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (p *payloadReceiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.bodies = append(p.bodies, body)
	p.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// refInPayload reads signal.evidence.ref of eventID from the received
// envelope bodies, as a receiver would.
func (p *payloadReceiver) refInPayload(t *testing.T, eventID string) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, body := range p.bodies {
		var envelope struct {
			Events []struct {
				EventID string `json:"event_id"`
				Signal  *struct {
					Evidence *struct {
						Ref string `json:"ref"`
					} `json:"evidence"`
				} `json:"signal"`
			} `json:"events"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatalf("a received body is not an envelope: %v", err)
		}
		for _, e := range envelope.Events {
			if e.EventID != eventID {
				continue
			}
			if e.Signal == nil || e.Signal.Evidence == nil {
				return ""
			}
			return e.Signal.Evidence.Ref
		}
	}
	t.Fatalf("event %s is in no received body", eventID)
	return ""
}

// objectContent is the step content store of the resolve route over the
// fake object store the step was seeded in.
type objectContent struct{ *fakeObjects }

func (objectContent) Put(context.Context, string, []byte, string, []byte) error { return nil }
func (objectContent) Delete(context.Context, []string) error                    { return nil }

// The reference a webhook received resolves through the central route: the
// token the receiver read from the body, as that exact string, by a
// Security auditor with no project membership and a reason. The answer is
// the referenced step side only (not the other step of the run), and the
// read writes one access row.
func TestSinkPayloadReferenceResolvesThroughTheCentralRoute(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`,
		`INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', 'content_level_ceiling', '"reference"', now() AT TIME ZONE 'UTC')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	receiver := &payloadReceiver{}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	signer := newTestSigner(t)
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks:     []Sink{newTestWebhook(t, server.URL, fixedKeys(oldKey), nil)},
		BatchSize: 50, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Referencer: &SignalReferencer{Signer: signer},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET content_level = 'reference' WHERE name = 'webhook'`); err != nil {
		t.Fatal(err)
	}

	objects := &fakeObjects{objects: map[string][]byte{}}
	const referenced, other = `{"tool_result":"the referenced part"}`, `{"tool_result":"another step of the run"}`
	step := seedExcerptStep(t, pool, objects, "exec-rt", 1, excerptStep{content: []byte(referenced)})
	seedExcerptStep(t, pool, objects, "exec-rt", 2, excerptStep{content: []byte(other)})
	eventID := appendOriginSignal(t, pool, "content.prompt_injection", securitysignal.OriginServer, "exec-rt", step.String()+":"+securitysignal.SideOutputs, 0, 4)
	awaitExportable(t, pool)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	token := receiver.refInPayload(t, eventID)
	if token == "" {
		t.Fatal("the webhook body carries no signal.evidence.ref")
	}

	var auditor int64
	if err := pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Payload auditor') RETURNING id`,
		"payload-"+uuid.NewString()+"@autotest.local").Scan(&auditor); err != nil {
		t.Fatalf("seed the auditor: %v", err)
	}
	if tag, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, auditor, adminaccess.RoleSecurityAuditor); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the Security auditor role: %v", err)
	}
	steps, err := repos.ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	resolver := legacyrbac.NewPostgresResolver(pool)
	handler := runevidence.NewReferenceHandler(runevidence.ReferenceConfig{
		Store:   runevidence.ReferenceStores{Steps: steps, Ledger: pool},
		Content: objectContent{objects}, Keys: signer, View: runevidence.SignalView(resolver, resolver),
	})
	router := chi.NewRouter()
	router.Post(runevidence.CentralReferencePath, handler.ResolveCentral)
	resolve := func(reference string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(runevidence.ReferenceRequest{Reference: reference, ReasonCode: runevidence.ReasonIncidentInvestigation})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, runevidence.CentralReferencePath, strings.NewReader(string(raw)))
		id := strconv.FormatInt(auditor, 10)
		request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession}))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	accessRows := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE action = 'POST resolve evidence reference'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The negative control: one changed byte of the received string is
	// refused and audits nothing.
	changed := []byte(token)
	changed[len(changed)/2] ^= 1
	if got := resolve(string(changed)); got.Code != http.StatusNotFound {
		t.Fatalf("a changed byte: %d %s", got.Code, got.Body)
	}
	if n := accessRows(); n != 0 {
		t.Fatalf("a refused read wrote %d access rows", n)
	}

	got := resolve(token)
	if got.Code != http.StatusOK {
		t.Fatalf("the received reference: %d %s", got.Code, got.Body)
	}
	var answer runevidence.ReferenceContent
	if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.SignalEventID != eventID || answer.RunID != "exec-rt" || answer.StepID != step.String() || answer.Side != securitysignal.SideOutputs {
		t.Fatalf("the reference resolved to %+v", answer)
	}
	if answer.Content.Content == nil || *answer.Content.Content != referenced {
		t.Fatalf("content %v, want the referenced part only", answer.Content.Content)
	}
	if n := accessRows(); n != 1 {
		t.Fatalf("%d access rows, want 1", n)
	}
}
