package agentidentity

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	coreagentidentity "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentidentity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentidentity/reconcile"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

type fakeExternal struct {
	err       error
	lastID    string
	lastVerb  string
	lastActor string
}

func (f *fakeExternal) Create(_ context.Context, req domain.ExternalIdentityRequest, by string) (domain.ExternalAgentIdentity, error) {
	f.lastActor = by
	return domain.ExternalAgentIdentity{ID: bindingID, Mode: req.Mode, State: domain.ExternalIdentityProvisioning,
		Ref: domain.ExternalRef{Provider: req.Provider, ProviderTenant: req.ProviderTenant}}, f.err
}

func (f *fakeExternal) List(context.Context, domain.ExternalListFilter) ([]domain.ExternalAgentIdentity, error) {
	return nil, f.err
}

func (f *fakeExternal) run(verb string) func(context.Context, string, string) (domain.ExternalAgentIdentity, error) {
	return func(_ context.Context, id, by string) (domain.ExternalAgentIdentity, error) {
		f.lastID, f.lastVerb, f.lastActor = id, verb, by
		return domain.ExternalAgentIdentity{ID: id, State: domain.ExternalIdentityActive}, f.err
	}
}

func (f *fakeExternal) Provision(ctx context.Context, id, by string) (domain.ExternalAgentIdentity, error) {
	return f.run("provision")(ctx, id, by)
}
func (f *fakeExternal) Activate(ctx context.Context, id, by string) (domain.ExternalAgentIdentity, error) {
	return f.run("activate")(ctx, id, by)
}
func (f *fakeExternal) Suspend(ctx context.Context, id, by string) (domain.ExternalAgentIdentity, error) {
	return f.run("suspend")(ctx, id, by)
}
func (f *fakeExternal) Resume(ctx context.Context, id, by string) (domain.ExternalAgentIdentity, error) {
	return f.run("resume")(ctx, id, by)
}
func (f *fakeExternal) Retire(ctx context.Context, id, by string) (domain.ExternalAgentIdentity, error) {
	return f.run("retire")(ctx, id, by)
}

// newExternalRouter mounts the handler with the gates router.go uses.
func newExternalRouter(t *testing.T, service ExternalService, permissions ...string) http.Handler {
	t.Helper()
	return newExternalRouterWith(t, service, nil, permissions...)
}

func newExternalRouterWith(t *testing.T, service ExternalService, drift DriftReader, permissions ...string) http.Handler {
	t.Helper()
	var drifts []DriftReader
	if drift != nil {
		drifts = append(drifts, drift)
	}
	h, err := NewExternal(service, drifts...)
	if err != nil {
		t.Fatal(err)
	}
	resolver := grants{userID: objectids.UserIDFromTestNumber(42), permissions: permissions}
	gate := func(required string) func(http.Handler) http.Handler {
		return apimw.RequireCentralPermissions(resolver, auth.PermissionModeAdministration, required)
	}
	manage, approve := gate(PermissionExternalManage), gate(PermissionBindingsApprove)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "token-7"})))
		})
	})
	r.Route("/api/v2/console", func(r chi.Router) {
		r.With(manage).Get("/external_agent_identities", h.ListExternalIdentities)
		r.With(manage).Post("/external_agent_identities", h.CreateExternalIdentity)
		r.With(manage).Get("/external_agent_identities/drift", h.ListDriftFindings)
		r.With(manage).Post("/external_agent_identities/{id}:provision", h.ProvisionExternalIdentity)
		r.With(manage, approve).Post("/external_agent_identities/{id}:activate", h.ActivateExternalIdentity)
		r.With(manage).Post("/external_agent_identities/{id}:suspend", h.SuspendExternalIdentity)
		r.With(manage).Post("/external_agent_identities/{id}:resume", h.ResumeExternalIdentity)
		r.With(manage).Post("/external_agent_identities/{id}:retire", h.RetireExternalIdentity)
	})
	return r
}

func TestActivationNeedsBothManageAndBindingApproval(t *testing.T) {
	path := "/api/v2/console/external_agent_identities/" + bindingID + ":activate"
	for _, perms := range [][]string{{PermissionExternalManage}, {PermissionBindingsApprove}} {
		if got := serve(newExternalRouter(t, &fakeExternal{}, perms...), http.MethodPost, path, "").Code; got != http.StatusForbidden {
			t.Errorf("activate with only %v = %d, want 403", perms, got)
		}
	}
	service := &fakeExternal{}
	got := serve(newExternalRouter(t, service, PermissionExternalManage, PermissionBindingsApprove), http.MethodPost, path, "")
	if got.Code != http.StatusOK || service.lastID != bindingID || service.lastVerb != "activate" || service.lastActor != "00000000-0000-0000-0000-000000000042" {
		t.Fatalf("activate = %d %s; service saw %+v", got.Code, got.Body, service)
	}
}

func TestExternalRoutesMapTypedErrors(t *testing.T) {
	path := "/api/v2/console/external_agent_identities/" + bindingID + ":provision"
	for err, want := range map[error]int{
		domain.ErrExternalTransition:               http.StatusConflict,
		domain.ErrNoApprovedBinding:                http.StatusConflict,
		domain.ErrDuplicateExternalIdentity:        http.StatusConflict,
		domain.ErrExternalIdentityNotFound:         http.StatusNotFound,
		domain.ErrInvalidExternalIdentity:          http.StatusBadRequest,
		domain.ErrIdentityModeNotAllowed:           http.StatusForbidden,
		coreagentidentity.ErrProviderNotConfigured: http.StatusServiceUnavailable,
		coreagentidentity.ErrProviderCall:          http.StatusBadGateway,
		context.DeadlineExceeded:                   http.StatusInternalServerError,
	} {
		got := serve(newExternalRouter(t, &fakeExternal{err: err}, PermissionExternalManage), http.MethodPost, path, "")
		if got.Code != want {
			t.Errorf("%v: status %d, want %d", err, got.Code, want)
		}
	}
}

func TestCreateExternalIdentityRefusesUnknownFieldsAndRecordsTheCaller(t *testing.T) {
	service := &fakeExternal{}
	router := newExternalRouter(t, service, PermissionExternalManage)
	bad := serve(router, http.MethodPost, "/api/v2/console/external_agent_identities", `{"client_secret":"x"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d", bad.Code)
	}
	got := serve(router, http.MethodPost, "/api/v2/console/external_agent_identities",
		`{"tenant_project_id":"00000000-0000-0000-0000-000000000007","application_id":"00000000-0000-0000-0000-000000000011","mode":"dedicated_agent","provider":"entra","provider_tenant":"t1"}`)
	if got.Code != http.StatusCreated || service.lastActor != "00000000-0000-0000-0000-000000000042" {
		t.Fatalf("create = %d %s", got.Code, got.Body)
	}
	var view map[string]any
	if err := json.Unmarshal(got.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["state"] != "provisioning" || view["external_id"] != nil || view["provider"] != "entra" {
		t.Fatalf("view = %v", view)
	}
}

type fakeDrift struct {
	findings     []reconcile.Finding
	health       []reconcile.ProviderHealth
	err          error
	lastProvider string
	lastLimit    int
}

func (f *fakeDrift) OpenFindings(_ context.Context, provider string, limit, _ int) ([]reconcile.Finding, error) {
	f.lastProvider, f.lastLimit = provider, limit
	return f.findings, f.err
}

func (f *fakeDrift) Health(context.Context) ([]reconcile.ProviderHealth, error) {
	return f.health, f.err
}

// #1154: the drift route lists open findings and provider health; it needs
// the external identity permission; an orphan has no record fields.
func TestDriftRouteListsOpenFindingsAndHealth(t *testing.T) {
	at := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	drift := &fakeDrift{
		findings: []reconcile.Finding{
			{ID: bindingID, Kind: reconcile.KindDisabled, Provider: "entra", ProviderTenant: "t1", ExternalID: "obj-1",
				ExternalAgentIdentityID: bindingID, TenantProjectID: objectids.ProjectIDFromTestNumber(7), ApplicationID: objectids.ApplicationIDFromTestNumber(11), RevocationEpoch: 4, DetectedAt: at, LastSeenAt: at},
			{ID: bindingID, Kind: reconcile.KindOrphan, Provider: "entra", ProviderTenant: "t1", ExternalID: "obj-2", DetectedAt: at, LastSeenAt: at},
		},
		health: []reconcile.ProviderHealth{{Provider: "entra", ConsecutiveFailures: 3, AdmissionDenied: true, LastPassAt: at},
			{Provider: "other"}},
	}
	path := "/api/v2/console/external_agent_identities/drift"
	if got := serve(newExternalRouterWith(t, &fakeExternal{}, drift), http.MethodGet, path, "").Code; got != http.StatusForbidden {
		t.Fatalf("without the permission = %d, want 403", got)
	}
	router := newExternalRouterWith(t, &fakeExternal{}, drift, PermissionExternalManage)
	got := serve(router, http.MethodGet, path+"?provider=entra&limit=5", "")
	if got.Code != http.StatusOK || drift.lastProvider != "entra" || drift.lastLimit != 5 {
		t.Fatalf("drift = %d %s; reader saw %q %d", got.Code, got.Body, drift.lastProvider, drift.lastLimit)
	}
	var body struct {
		Rows      []map[string]any `json:"rows"`
		Providers []map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Rows) != 2 || body.Rows[0]["kind"] != "disabled" || body.Rows[0]["revocation_epoch"] != float64(4) ||
		body.Rows[1]["external_agent_identity_id"] != nil || body.Rows[1]["tenant_project_id"] != nil {
		t.Fatalf("rows = %v", body.Rows)
	}
	if len(body.Providers) != 1 || body.Providers[0]["admission_denied"] != true || body.Providers[0]["last_success_at"] != nil {
		t.Fatalf("providers = %v", body.Providers)
	}
	for _, query := range []string{"?provider=Bad%20Name", "?limit=0", "?limit=201", "?offset=-1", "?state=active", "?tenant_project_id=7"} {
		if got := serve(router, http.MethodGet, path+query, "").Code; got != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", query, got)
		}
	}
	drift.err = errors.New("db down")
	if got := serve(router, http.MethodGet, path, ""); got.Code != http.StatusInternalServerError || bytesContain(got.Body.Bytes(), "db down") {
		t.Fatalf("a store error = %d %s", got.Code, got.Body)
	}
	empty := serve(newExternalRouter(t, &fakeExternal{}, PermissionExternalManage), http.MethodGet, path, "")
	if empty.Code != http.StatusOK || empty.Body.String() != "{\"providers\":[],\"rows\":[]}\n" {
		t.Fatalf("no drift reader = %d %q", empty.Code, empty.Body)
	}
}

func bytesContain(b []byte, s string) bool { return strings.Contains(string(b), s) }
