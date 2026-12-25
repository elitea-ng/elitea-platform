package retention

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type fakeStore struct {
	platform    retention.Policy
	hasPlatform bool
	override    *retention.Policy
	actor       objectids.UserID
	hold        retention.Hold
	policies    []retention.Policy
}

func (f *fakeStore) ListPolicies(context.Context) ([]retention.Policy, error) {
	if f.policies != nil {
		return f.policies, nil
	}
	return []retention.Policy{{Class: retention.ClassConversation}}, nil
}

// The three writes call the check as the PostgreSQL store does, with the
// same moves (retention.PlatformChange, OverrideChange, OverrideDelete).
func (f *fakeStore) SetPlatformPolicy(
	_ context.Context, p retention.Policy, actor objectids.UserID, check retention.WriteCheck,
) (retention.Policy, error) {
	if err := retention.ValidatePlatform(p); err != nil {
		return retention.Policy{}, apierr.BadRequest(err.Error())
	}
	var prior *retention.Policy
	if f.hasPlatform {
		prior = &f.platform
	}
	if err := check.Run(retention.PlatformChange(prior, p)); err != nil {
		return retention.Policy{}, err
	}
	f.platform, f.hasPlatform, f.actor = p, true, actor
	return p, nil
}

func (f *fakeStore) SetProjectOverride(
	_ context.Context, p retention.Policy, _ objectids.UserID, check retention.WriteCheck,
) (retention.Policy, error) {
	if err := check.Run(retention.OverrideChange(f.platform, f.override, p)); err != nil {
		return retention.Policy{}, err
	}
	f.override = &p
	return p, nil
}

func (f *fakeStore) DeleteProjectOverride(_ context.Context, _ retention.DataClass, _ objectids.ProjectID, check retention.WriteCheck) error {
	if f.override == nil {
		return apierr.NotFound("no override for this project and data class")
	}
	if err := check.Run(retention.OverrideDelete(f.platform, *f.override)); err != nil {
		return err
	}
	f.override = nil
	return nil
}

func (f *fakeStore) ListHolds(context.Context, bool) ([]retention.Hold, error) { return nil, nil }

func (f *fakeStore) CreateHold(_ context.Context, h retention.Hold) (retention.Hold, error) {
	if err := retention.ValidateHold(h); err != nil {
		return retention.Hold{}, apierr.BadRequest(err.Error())
	}
	h.ID = objectids.ObjectIDFromTestNumber(9)
	f.hold = h
	return h, nil
}

func (f *fakeStore) ReleaseHold(_ context.Context, id objectids.ObjectID, actor objectids.UserID, _ string) (retention.Hold, error) {
	return retention.Hold{ID: id, Scope: retention.HoldUser, CreatedBy: actor}, nil
}

func serve(t *testing.T, h *Handler, method, pattern, target, body string) (*httptest.ResponseRecorder, audit.Annotation) {
	t.Helper()
	router := chi.NewRouter()
	var slot *audit.AnnotationSlot
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, s := audit.ContextWithAnnotationSlot(r.Context())
			slot = s
			ctx = auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000005", UserID: "00000000-0000-0000-0000-000000000005"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	switch method {
	case http.MethodPut:
		router.Put(pattern, h.SetPlatformPolicy)
	case http.MethodPost:
		router.Post(pattern, h.CreateHold)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	annotation, _ := slot.Read()
	return rec, annotation
}

func TestPolicyUpdateIsStoredAndAnnotated(t *testing.T) {
	store := &fakeStore{}
	rec, annotation := serve(t, NewHandler(store), http.MethodPut, "/retention/policies/{dataClass}",
		"/retention/policies/conversation", `{"min_age_days": 30, "max_age_days": 365, "allow_project_override": true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if store.actor != objectids.UserIDFromTestNumber(5) || store.platform.MaxAgeDays == nil || *store.platform.MaxAgeDays != 365 ||
		store.platform.MinAgeDays != 30 || !store.platform.AllowProjectOverride {
		t.Fatalf("stored %+v by %s", store.platform, store.actor)
	}
	if annotation.Action != "retention.policy.update" || !strings.Contains(annotation.EntityName, "365") {
		t.Fatalf("annotation %+v", annotation)
	}
}

func TestInvalidPolicyIsRefused(t *testing.T) {
	rec, _ := serve(t, NewHandler(&fakeStore{}), http.MethodPut, "/retention/policies/{dataClass}",
		"/retention/policies/gateway_request_log",
		`{"min_age_days": 0, "max_age_days": null, "allow_project_override": false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
}

// The PUT replaces the row, so every field is required: an omitted field
// used to reset min_age_days to 0 and allow_project_override to false
// silently. null max_age_days is a value (keep forever), not an omission.
func TestPolicyUpdateRequiresEveryField(t *testing.T) {
	for _, body := range []string{
		`{"max_age_days": 365, "allow_project_override": true}`,
		`{"min_age_days": 30, "allow_project_override": true}`,
		`{"min_age_days": 30, "max_age_days": 365}`,
		`{"min_age_days": null, "max_age_days": 365, "allow_project_override": true}`,
		`{"min_age_days": 30, "max_age_days": 365, "allow_project_override": null}`,
		`{}`,
	} {
		store := &fakeStore{}
		rec, _ := serve(t, NewHandler(store), http.MethodPut, "/retention/policies/{dataClass}",
			"/retention/policies/conversation", body)
		if rec.Code != http.StatusBadRequest || store.actor != (objectids.UserID{}) {
			t.Errorf("%s: status %d, stored by %s; want 400 and nothing stored", body, rec.Code, store.actor)
		}
	}
	store := &fakeStore{}
	rec, _ := serve(t, NewHandler(store), http.MethodPut, "/retention/policies/{dataClass}",
		"/retention/policies/conversation", `{"min_age_days": 0, "max_age_days": null, "allow_project_override": false}`)
	if rec.Code != http.StatusOK || store.platform.MaxAgeDays != nil {
		t.Fatalf("keep forever: status %d, stored %+v", rec.Code, store.platform)
	}
}

func TestHoldCreateIsAnnotatedWithItsID(t *testing.T) {
	store := &fakeStore{}
	rec, annotation := serve(t, NewHandler(store), http.MethodPost, "/legal_holds", "/legal_holds",
		`{"scope": "user", "user_id": "00000000-0000-0000-0000-000000000012", "reason": "matter 7"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if store.hold.CreatedBy != objectids.UserIDFromTestNumber(5) || annotation.Action != "legal_hold.create" ||
		annotation.EntityGUID == nil || *annotation.EntityGUID != objectids.ObjectIDFromTestNumber(9) || annotation.EntityName != "user 00000000-0000-0000-0000-000000000012" {
		t.Fatalf("hold %+v annotation %+v", store.hold, annotation)
	}
}

func TestZeroHandlerAnswers503(t *testing.T) {
	rec, _ := serve(t, &Handler{}, http.MethodPost, "/legal_holds", "/legal_holds", `{}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}

// Every data class names what enforces it, security_signal included (#2331,
// enforced by the epoch sweeper since #2631).
func TestListReturnsEnforcedByForEveryClass(t *testing.T) {
	store := &fakeStore{}
	for _, class := range retention.Classes {
		store.policies = append(store.policies, retention.Policy{Class: class})
	}
	rec := httptest.NewRecorder()
	NewHandler(store).ListPolicies(rec, httptest.NewRequest(http.MethodGet, "/retention/policies", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		Policies []struct {
			DataClass  string `json:"data_class"`
			FloorDays  int    `json:"floor_days"`
			EnforcedBy string `json:"enforced_by"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Policies) != len(retention.Classes) {
		t.Fatalf("%d policies, want %d", len(body.Policies), len(retention.Classes))
	}
	for _, p := range body.Policies {
		if p.EnforcedBy == "" {
			t.Errorf("%s has no enforced_by", p.DataClass)
		}
		if p.DataClass == string(retention.ClassSecuritySignal) &&
			(p.FloorDays != 30 || !strings.Contains(p.EnforcedBy, "scheduler.security_signal_retention")) {
			t.Errorf("security_signal: floor %d, enforced_by %q", p.FloorDays, p.EnforcedBy)
		}
	}
}

// The reconcile window guard (ADR-0058 E1.9b, issue 2649): with the
// security signal stream's max_age at 3 days, a gateway_request_log
// maximum below it is refused with a message that names the stream and the
// chart value to lower first, and nothing is stored; 3 days and more are
// stored. Other classes, and a handler without a window, are not checked.
func TestSignalStreamWindowGuardsTheRequestLogRetention(t *testing.T) {
	const window = 72 * time.Hour
	put := func(h *Handler, class string, maxDays int) *httptest.ResponseRecorder {
		rec, _ := serve(t, h, http.MethodPut, "/retention/policies/{dataClass}", "/retention/policies/"+class,
			fmt.Sprintf(`{"min_age_days": 1, "max_age_days": %d, "allow_project_override": false}`, maxDays))
		return rec
	}

	store := &fakeStore{}
	rec := put(NewHandler(store).WithSignalStreamWindow(window), "gateway_request_log", 2)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("2 days under a 3-day window: status %d, want 400: %s", rec.Code, rec.Body)
	}
	for _, want := range []string{"GATEWAY_SECURITY_SIGNALS", "natsBootstrap.securitySignals.retentionDays", "3 days", "first"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("refusal %s does not name %q", rec.Body, want)
		}
	}
	if store.hasPlatform {
		t.Fatalf("a refused write stored %+v", store.platform)
	}

	for _, days := range []int{3, 92} {
		store := &fakeStore{}
		if rec := put(NewHandler(store).WithSignalStreamWindow(window), "gateway_request_log", days); rec.Code != http.StatusOK {
			t.Fatalf("%d days under a 3-day window: status %d: %s", days, rec.Code, rec.Body)
		}
		if !store.hasPlatform || *store.platform.MaxAgeDays != days {
			t.Fatalf("%d days: stored %+v", days, store.platform)
		}
	}

	// Another class is not the reconcile routine's.
	if rec := put(NewHandler(&fakeStore{}).WithSignalStreamWindow(window), "conversation", 1); rec.Code != http.StatusOK {
		t.Fatalf("conversation: status %d: %s", rec.Code, rec.Body)
	}
	// A window that is not a whole number of days needs the days that cover it.
	if rec := put(NewHandler(&fakeStore{}).WithSignalStreamWindow(100*time.Hour), "gateway_request_log", 4); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "at least 5 days") {
		t.Fatalf("4 days under a 100h window: status %d: %s", rec.Code, rec.Body)
	}
	// A maximum stored under the window before the upgrade may be kept or
	// lengthened (review of #3256), not shortened.
	stored := func(n int) *fakeStore {
		return &fakeStore{platform: retention.Policy{Class: retention.ClassGatewayRequestLog, MinAgeDays: 1, MaxAgeDays: &n}, hasPlatform: true}
	}
	if rec := put(NewHandler(stored(2)).WithSignalStreamWindow(window), "gateway_request_log", 2); rec.Code != http.StatusOK {
		t.Fatalf("keeping a stored 2-day maximum: status %d: %s", rec.Code, rec.Body)
	}
	if rec := put(NewHandler(stored(1)).WithSignalStreamWindow(window), "gateway_request_log", 2); rec.Code != http.StatusOK {
		t.Fatalf("lengthening a stored 1-day maximum to 2: status %d: %s", rec.Code, rec.Body)
	}
	if rec := put(NewHandler(stored(2)).WithSignalStreamWindow(window), "gateway_request_log", 1); rec.Code != http.StatusBadRequest {
		t.Fatalf("shortening a stored 2-day maximum to 1: status %d: %s", rec.Code, rec.Body)
	}
	// No window: nothing checked beyond the class bounds.
	if rec := put(NewHandler(&fakeStore{}), "gateway_request_log", 1); rec.Code != http.StatusOK {
		t.Fatalf("no window: status %d: %s", rec.Code, rec.Body)
	}
}
