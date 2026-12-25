package pipelinetriggers_test

// The change of owner of a webhook (ADR-0069 decision 7a, issue 4554).

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The members of these tests. The administrator holds the run permission and
// the manage permission; the others hold the run permission only, apart from
// the one who holds nothing.
var (
	oldOwner      = objectids.UserIDFromTestNumber(41)
	administrator = objectids.UserIDFromTestNumber(42)
	otherMember   = objectids.UserIDFromTestNumber(43)
	newcomer      = objectids.UserIDFromTestNumber(44)
	outsider      = objectids.UserIDFromTestNumber(45)
)

// membersPermissions is a resolver with a list of permissions for each member.
type membersPermissions struct {
	mu      sync.Mutex
	granted map[string][]string
}

func (p *membersPermissions) ResolvePermissions(
	_ context.Context, principal auth.User, _ string, projectID string,
) (auth.PermissionResolution, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if projectID != homeProject {
		return auth.PermissionResolution{}, nil
	}
	id, _ := objectids.Param[objectids.UserID](principal.UserID)
	return auth.PermissionResolution{UserID: id, Permissions: p.granted[principal.UserID]}, nil
}

func (p *membersPermissions) take(user objectids.UserID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.granted, user.String())
}

// voidedGrants is a grant store that only counts.
type voidedGrants struct {
	calls []uuid.UUID
	fail  bool
}

func (v *voidedGrants) VoidWebhookGrants(_ context.Context, _ objectids.ProjectID, id uuid.UUID, _ string) error {
	v.calls = append(v.calls, id)
	if v.fail {
		return fmt.Errorf("the grant store is down")
	}
	return nil
}

// ownerHarness is the webhook harness with several members. The caller of a
// request is the member named in the X-Test-User header, as a test number.
type ownerHarness struct {
	*harness
	members *membersPermissions
	grants  *voidedGrants
	conns   *fakeConnections
}

func newOwnerHarness(t *testing.T) *ownerHarness {
	t.Helper()
	h := newWebhookHarness(t)
	run := []string{pipelinetriggers.RunPermission}
	members := &membersPermissions{granted: map[string][]string{
		oldOwner.String():      run,
		administrator.String(): {pipelinetriggers.RunPermission, pipelinetriggers.ManagePermission},
		otherMember.String():   run,
		newcomer.String():      run,
	}}
	h.handler = pipelinetriggers.NewPlatformHandler(h.pool, h.start, h.vault, members, h.recorder, nil, nil, nil)
	grants := &voidedGrants{}
	conns := &fakeConnections{}
	h.handler.UseGrantVoider(grants)
	h.handler.UseConnectionChecker(conns)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if number, err := strconv.ParseUint(r.Header.Get("X-Test-User"), 10, 64); err == nil {
				id := objectids.UserIDFromTestNumber(number).String()
				r = r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: id, UserID: id, Email: "member@example.com"}))
			}
			next.ServeHTTP(w, r)
		})
	})
	router.Post(pipelinetriggers.WebhookPath, h.handler.Webhook)
	mountWebhookRoutes(router, h.handler)
	h.router = router
	return &ownerHarness{harness: h, members: members, grants: grants, conns: conns}
}

// as sends a request as one member.
func (o *ownerHarness) as(t *testing.T, user objectids.UserID, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	return o.do(t, method, target, body, map[string]string{"X-Test-User": testNumber(user)})
}

// testNumber is the number a test id was made from.
func testNumber(user objectids.UserID) string {
	for _, candidate := range []uint64{41, 42, 43, 44, 45} {
		if objectids.UserIDFromTestNumber(candidate) == user {
			return strconv.FormatUint(candidate, 10)
		}
	}
	return "0"
}

func (o *ownerHarness) state(t *testing.T, id string) (state, owner, onApproval string) {
	t.Helper()
	var approval *string
	if err := o.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT state, owner_id::text, on_approval_required FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), id,
	).Scan(&state, &owner, &approval); err != nil {
		t.Fatalf("read the webhook: %v", err)
	}
	if approval != nil {
		onApproval = *approval
	}
	return state, owner, onApproval
}

func (o *ownerHarness) seed(t *testing.T) seededWebhook {
	t.Helper()
	return o.seedWebhook(t, webhookSeed{owner: oldOwner, onApprovalRequired: "skip"})
}

func ownerBodyOf(user objectids.UserID) string { return fmt.Sprintf(`{"owner_id":%q}`, user.String()) }

func (o *ownerHarness) call(t *testing.T, id, secret string) int {
	t.Helper()
	return o.callHook(t, id, secret)
}

func TestAnAdministratorTakesAWebhookAtOnceAndTheOldSecretStops(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	if code := o.call(t, hook.id, hook.secret); code != http.StatusAccepted {
		t.Fatalf("before the change the webhook runs: status = %d", code)
	}
	response := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(administrator))
	if response.Code != http.StatusOK {
		t.Fatalf("take: status = %d, body = %s", response.Code, response.Body.String())
	}
	answer := decode(t, response)
	newSecret := secretOf(t, answer)
	state, owner, onApproval := o.state(t, hook.id)
	if state != "active" || owner != administrator.String() {
		t.Fatalf("state = %s, owner = %s, want active and the administrator", state, owner)
	}
	if onApproval != "notify_and_wait" {
		t.Fatalf("on_approval_required = %q, want notify_and_wait: the old owner chose skip", onApproval)
	}
	if code := o.call(t, hook.id, hook.secret); code != http.StatusUnauthorized {
		t.Fatalf("the old secret: status = %d, want 401", code)
	}
	if code := o.call(t, hook.id, newSecret); code != http.StatusAccepted {
		t.Fatalf("the new secret: status = %d, want 202", code)
	}
	if len(o.grants.calls) != 1 {
		t.Fatalf("the grant store was asked to void %d times, want 1", len(o.grants.calls))
	}
}

func TestAWebhookRunsForNobodyWhileItWaitsForTheNewOwner(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	response := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(newcomer))
	if response.Code != http.StatusOK {
		t.Fatalf("ask: status = %d, body = %s", response.Code, response.Body.String())
	}
	answer := decode(t, response)
	if answer["state"] != "pending_acceptance" || answer["pending_owner_id"] != newcomer.String() {
		t.Fatalf("answer = %v, want pending_acceptance for the new owner", answer)
	}
	if answer["secret"] != nil {
		t.Fatalf("a request must not show a secret: %v", answer)
	}
	if code := o.call(t, hook.id, hook.secret); code != http.StatusUnauthorized && code != http.StatusConflict {
		t.Fatalf("a pending webhook for the old owner's secret: status = %d, want it refused", code)
	}
	if _, started := o.start.last(); started {
		t.Fatal("a pending webhook started a run, want none")
	}
	if _, owner, _ := o.state(t, hook.id); owner != oldOwner.String() {
		t.Fatalf("the owner changed before the answer: %s", owner)
	}
}

func TestTheNewOwnerAcceptsAndTheChangeTakesEffect(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(newcomer))

	view := o.as(t, newcomer, http.MethodGet, hookPath(hook.id)+"/owner_change", "")
	if view.Code != http.StatusOK {
		t.Fatalf("read the request: status = %d, body = %s", view.Code, view.Body.String())
	}
	if decode(t, view)["pending_owner_id"] != newcomer.String() {
		t.Fatalf("the request view does not name the new owner: %s", view.Body.String())
	}
	if code := o.as(t, otherMember, http.MethodPost, hookPath(hook.id)+":accept_owner", "").Code; code != http.StatusNotFound {
		t.Fatalf("another member answers: status = %d, want 404", code)
	}
	if code := o.as(t, oldOwner, http.MethodPost, hookPath(hook.id)+":accept_owner", "").Code; code != http.StatusForbidden {
		t.Fatalf("the former owner answers: status = %d, want 403", code)
	}
	accepted := o.as(t, newcomer, http.MethodPost, hookPath(hook.id)+":accept_owner", "")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status = %d, body = %s", accepted.Code, accepted.Body.String())
	}
	newSecret := secretOf(t, decode(t, accepted))
	state, owner, onApproval := o.state(t, hook.id)
	if state != "active" || owner != newcomer.String() || onApproval != "notify_and_wait" {
		t.Fatalf("state = %s, owner = %s, on_approval_required = %s", state, owner, onApproval)
	}
	if code := o.call(t, hook.id, hook.secret); code != http.StatusUnauthorized {
		t.Fatalf("the old secret: status = %d, want 401", code)
	}
	if code := o.call(t, hook.id, newSecret); code != http.StatusAccepted {
		t.Fatalf("the new secret: status = %d, want 202", code)
	}
	if len(o.grants.calls) != 1 {
		t.Fatalf("the grant store was asked to void %d times, want 1", len(o.grants.calls))
	}
	var request *string
	if err := o.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT pending_owner_id::text FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), hook.id).Scan(&request); err != nil || request != nil {
		t.Fatalf("the request is not cleared: %v %v", request, err)
	}
}

func TestAWebhookGoesBackWhenTheNewOwnerDeclinesOrTheRequestIsCancelled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(o *ownerHarness, t *testing.T, id string) int
	}{
		{"decline", func(o *ownerHarness, t *testing.T, id string) int {
			return o.as(t, newcomer, http.MethodPost, hookPath(id)+":decline_owner", "").Code
		}},
		{"cancel", func(o *ownerHarness, t *testing.T, id string) int {
			return o.as(t, administrator, http.MethodPost, hookPath(id)+":cancel_owner_change", "").Code
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newOwnerHarness(t)
			hook := o.seed(t)
			o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(newcomer))
			if code := tc.answer(o, t, hook.id); code != http.StatusOK {
				t.Fatalf("%s: status = %d", tc.name, code)
			}
			state, owner, onApproval := o.state(t, hook.id)
			if state != "active" || owner != oldOwner.String() || onApproval != "skip" {
				t.Fatalf("state = %s, owner = %s, on_approval_required = %s: the former owner keeps all of it", state, owner, onApproval)
			}
			if code := o.call(t, hook.id, hook.secret); code != http.StatusAccepted {
				t.Fatalf("the secret was regenerated by a %s: status = %d", tc.name, code)
			}
			if len(o.grants.calls) != 0 {
				t.Fatalf("a %s voided grants", tc.name)
			}
		})
	}
}

func TestAWebhookWhoseFormerOwnerLostAccessIsSuspendedAfterADecline(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(newcomer))
	o.members.take(oldOwner)
	if code := o.as(t, newcomer, http.MethodPost, hookPath(hook.id)+":decline_owner", "").Code; code != http.StatusOK {
		t.Fatalf("decline: status = %d", code)
	}
	if state, _, _ := o.state(t, hook.id); state != "suspended" {
		t.Fatalf("state = %s, want suspended: the former owner cannot run it", state)
	}
}

func TestOnlyAnAdministratorChangesAnOwner(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	// The current owner and a member without the permission cannot.
	for _, user := range []objectids.UserID{oldOwner, otherMember} {
		response := o.as(t, user, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(newcomer))
		want := http.StatusForbidden
		if user == otherMember {
			want = http.StatusNotFound
		}
		if response.Code != want {
			t.Fatalf("member %s: status = %d, want %d", testNumber(user), response.Code, want)
		}
	}
	if state, owner, _ := o.state(t, hook.id); state != "active" || owner != oldOwner.String() {
		t.Fatalf("a refused request changed the webhook: %s %s", state, owner)
	}
	// An owner cannot give it away either: the same refusal for a cancel.
	if code := o.as(t, oldOwner, http.MethodPost, hookPath(hook.id)+":cancel_owner_change", "").Code; code != http.StatusForbidden {
		t.Fatalf("the owner cancels: status = %d, want 403", code)
	}
}

func TestANewOwnerWhoCannotRunTheAgentIsRefused(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	response := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(outsider))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", response.Code, response.Body.String())
	}
	if state, _, _ := o.state(t, hook.id); state != "active" {
		t.Fatalf("state = %s, want it unchanged", state)
	}
}

func TestAFailedConnectionCheckLeavesTheOwnerAsItWas(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	o.conns.problems = []pipelinetriggers.ConnectionProblem{{Reason: "missing", Message: "no connection"}}
	response := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(administrator))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", response.Code, response.Body.String())
	}
	state, owner, onApproval := o.state(t, hook.id)
	if state != "active" || owner != oldOwner.String() || onApproval != "skip" {
		t.Fatalf("a refused change touched the webhook: %s %s %s", state, owner, onApproval)
	}
	if code := o.call(t, hook.id, hook.secret); code != http.StatusAccepted {
		t.Fatalf("the secret changed with the refused change: status = %d", code)
	}
}

func TestAFailedGrantVoidLeavesTheOwnerAsItWas(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	o.grants.fail = true
	response := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":change_owner", ownerBodyOf(administrator))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	if _, owner, _ := o.state(t, hook.id); owner != oldOwner.String() {
		t.Fatalf("the owner changed although the grants were not voided: %s", owner)
	}
}

func TestASuspendedWebhookStaysStoppedUntilResumed(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	o.setWebhookState(t, hook.id, "suspended")
	// The owner regains access: it is in the permission list already. The
	// webhook must still not run.
	if code := o.call(t, hook.id, hook.secret); code == http.StatusAccepted {
		t.Fatalf("a suspended webhook ran after its owner regained access")
	}
	// An administrator resumes it as a change of owner.
	response := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":resume", "")
	if response.Code != http.StatusOK {
		t.Fatalf("resume: status = %d, body = %s", response.Code, response.Body.String())
	}
	newSecret := secretOf(t, decode(t, response))
	if state, owner, _ := o.state(t, hook.id); state != "active" || owner != administrator.String() {
		t.Fatalf("state = %s, owner = %s", state, owner)
	}
	if code := o.call(t, hook.id, hook.secret); code != http.StatusUnauthorized {
		t.Fatalf("the old secret after the resume: status = %d, want 401", code)
	}
	if code := o.call(t, hook.id, newSecret); code != http.StatusAccepted {
		t.Fatalf("the new secret after the resume: status = %d, want 202", code)
	}
}

func TestAnAdministratorSeesEveryWebhookAndPausesAnothersButChangesNothingElse(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	own := o.seedWebhook(t, webhookSeed{owner: otherMember, name: "Other"})

	list := func(user objectids.UserID, query string) []any {
		response := o.as(t, user, http.MethodGet, fmt.Sprintf("/api/v2/projects/%s/inbound_webhooks%s", homeProject, query), "")
		if response.Code != http.StatusOK {
			t.Fatalf("list: status = %d, body = %s", response.Code, response.Body.String())
		}
		items, _ := decode(t, response)["items"].([]any)
		return items
	}
	if got := len(list(administrator, "")); got != 2 {
		t.Fatalf("the administrator lists %d webhooks, want 2", got)
	}
	if got := len(list(administrator, "?owner_id="+oldOwner.String())); got != 1 {
		t.Fatalf("the administrator filters by owner and lists %d, want 1", got)
	}
	if got := len(list(otherMember, "")); got != 1 {
		t.Fatalf("a member lists %d webhooks, want their own 1", got)
	}
	_ = own

	if code := o.as(t, administrator, http.MethodPost, hookPath(hook.id)+":pause", "").Code; code != http.StatusOK {
		t.Fatalf("pause another's webhook: status = %d", code)
	}
	if code := o.as(t, administrator, http.MethodPatch, hookPath(hook.id), `{"name":"Renamed"}`).Code; code != http.StatusForbidden {
		t.Fatalf("rename another's webhook: status = %d, want 403", code)
	}
	raised := o.as(t, administrator, http.MethodPatch, hookPath(hook.id), `{"max_in_flight":8}`)
	if raised.Code != http.StatusOK {
		t.Fatalf("raise a limit: status = %d, body = %s", raised.Code, raised.Body.String())
	}
	if code := o.as(t, otherMember, http.MethodPost, hookPath(hook.id)+":pause", "").Code; code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("a member pauses another's webhook: status = %d", code)
	}
}

// annotatedAs serves one request as one member with an annotation slot, as the
// audit middleware does, and returns the action the handler wrote there.
func (o *ownerHarness) annotatedAs(t *testing.T, user objectids.UserID, method, target, body string) string {
	t.Helper()
	inner := o.router
	var slot *audit.AnnotationSlot
	defer func() { o.router = inner }()
	outer := chi.NewRouter()
	outer.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, s := audit.ContextWithAnnotationSlot(r.Context())
			slot = s
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	outer.Handle("/*", inner)
	o.router = outer
	response := o.as(t, user, method, target, body)
	if response.Code != http.StatusOK {
		t.Fatalf("%s %s = %d, body = %s", method, target, response.Code, response.Body.String())
	}
	annotation, ok := slot.Read()
	if !ok {
		t.Fatalf("%s %s wrote no annotation", method, target)
	}
	return annotation.Action
}

func TestEveryStepOfAChangeIsAnAuditEvent(t *testing.T) {
	o := newOwnerHarness(t)
	hook := o.seed(t)
	path := hookPath(hook.id)
	steps := []struct {
		user         objectids.UserID
		suffix, body string
		action       string
	}{
		{administrator, ":change_owner", ownerBodyOf(newcomer), "inbound_webhook.owner_change_requested"},
		{newcomer, ":decline_owner", "", "inbound_webhook.owner_change_declined"},
		{administrator, ":change_owner", ownerBodyOf(newcomer), "inbound_webhook.owner_change_requested"},
		{administrator, ":cancel_owner_change", "", "inbound_webhook.owner_change_cancelled"},
		{administrator, ":change_owner", ownerBodyOf(newcomer), "inbound_webhook.owner_change_requested"},
		{newcomer, ":accept_owner", "", "inbound_webhook.owner_change_accepted"},
	}
	for _, step := range steps {
		if got := o.annotatedAs(t, step.user, http.MethodPost, path+step.suffix, step.body); got != step.action {
			t.Errorf("%s: action = %q, want %q", step.suffix, got, step.action)
		}
	}
	regenerated := false
	for _, event := range o.recorder.all() {
		regenerated = regenerated || event.Action == "inbound_webhook.regenerate"
	}
	if !regenerated {
		t.Fatal("an accepted change wrote no regenerate event")
	}
}
