package adminaccess_test

// ADR-0058 E2.9 (#2570): each refusal of the role policy written through
// the single refusal writer (adminaccess.Write) is one
// access.escalation_refused signal, with the code, the role and the
// permissions involved, in the platform partition for the administration
// plane and in the project's partition for the project plane.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type sinkRecorder struct {
	mu  sync.Mutex
	got []accesssignal.Refusal
}

func (s *sinkRecorder) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, r)
}

func writeWithSink(t *testing.T, refusal *adminaccess.Refusal) (*sinkRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	sink := &sinkRecorder{}
	ctx := accesssignal.WithSink(context.Background(), sink)
	ctx = auth.ContextWithUser(ctx, auth.User{ID: objectids.UserIDFromTestNumber(5).String(), UserID: objectids.UserIDFromTestNumber(5).String()})
	req := httptest.NewRequest(http.MethodPut, "/api/v2/admin/permissions/administration/administration", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	adminaccess.Write(rec, req, refusal)
	return sink, rec
}

// One test per refusal code: one signal with that code.
func TestEachRolePolicyRefusalIsOneEscalationSignal(t *testing.T) {
	for _, code := range []string{
		adminaccess.CodePermissionNotHeld, adminaccess.CodeOwnRoleLocked, adminaccess.CodeReservedPermission,
		adminaccess.CodeSuperAdminRequired, adminaccess.CodeSelfEscalation, adminaccess.CodeCallerUnresolved,
	} {
		t.Run(code, func(t *testing.T) {
			sink, rec := writeWithSink(t, &adminaccess.Refusal{
				Code: code, Message: "refused", Role: "editor", Permissions: []string{"admin.auth.users"},
			})
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d", rec.Code)
			}
			if len(sink.got) != 1 {
				t.Fatalf("signals = %+v, want one", sink.got)
			}
			r := sink.got[0]
			if r.Kind != accesssignal.KindEscalationRefused || r.Code != code || r.Role != "editor" ||
				!r.ProjectID.IsZero() || r.UserGUID != objectids.UserIDFromTestNumber(5) || !slices.Equal(r.Permissions, []string{"admin.auth.users"}) {
				t.Fatalf("refusal = %+v", r)
			}
		})
	}
}

// The codes Write answers that are not the role policy's stay audit only.
func TestOtherRefusalCodesRaiseNoEscalationSignal(t *testing.T) {
	for _, code := range []string{adminaccess.CodeLastAdministrator, adminaccess.CodeRoleManagedByGroup, "reserved_account"} {
		sink, _ := writeWithSink(t, &adminaccess.Refusal{Code: code, Message: "refused"})
		if len(sink.got) != 0 {
			t.Fatalf("%s raised %+v", code, sink.got)
		}
	}
}

func TestProjectPlaneRefusalIsInTheProjectsPartition(t *testing.T) {
	sink, rec := writeWithSink(t, &adminaccess.Refusal{
		Code: adminaccess.CodePermissionNotHeld, Message: "refused", Role: "admin", PlaneProjectID: objectids.ProjectIDFromTestNumber(31),
	})
	if len(sink.got) != 1 || sink.got[0].ProjectID != objectids.ProjectIDFromTestNumber(31) {
		t.Fatalf("signals = %+v, want one in project 31", sink.got)
	}
	// PlaneProjectID is not part of the answer.
	_, plain := writeWithSink(t, &adminaccess.Refusal{
		Code: adminaccess.CodePermissionNotHeld, Message: "refused", Role: "admin",
	})
	if rec.Body.String() != plain.Body.String() {
		t.Fatalf("body %s differs from %s", rec.Body.String(), plain.Body.String())
	}
}

// A permission that is not a permission name never reaches a label.
func TestEscalationSignalNamesOnlyPermissionNames(t *testing.T) {
	sink, _ := writeWithSink(t, &adminaccess.Refusal{
		Code: adminaccess.CodePermissionNotHeld, Message: "refused", Role: "editor",
		Permissions: []string{"admin.auth.users", "Robert'); DROP", "a\nb", "x.y_z"},
	})
	want := []string{"admin.auth.users", adminaccess.UnknownPermission, "x.y_z"}
	if len(sink.got) != 1 || !slices.Equal(sink.got[0].Permissions, want) {
		t.Fatalf("permissions = %+v, want %v", sink.got, want)
	}
}

// The audit row annotation and the answer are what they were.
func TestEscalationSignalLeavesTheAuditAnnotationAlone(t *testing.T) {
	ctx, slot := audit.ContextWithAnnotationSlot(accesssignal.WithSink(context.Background(), &sinkRecorder{}))
	req := httptest.NewRequest(http.MethodPut, "/x", nil).WithContext(ctx)
	adminaccess.Write(httptest.NewRecorder(), req, adminaccess.NotHeld("refused", "editor", []string{"admin.auth.users"}))
	a, present := slot.Read()
	if !present || a.Action != adminaccess.RefusalAuditAction || a.EntityName != "editor" {
		t.Fatalf("annotation = %+v", a)
	}
}

// reviewedEscalationSeverity is the severity decision for every refusal
// code of the role policy (ADR-0058 decision 2): a new code must be added
// here, after its severity is decided in the registry.
var reviewedEscalationSeverity = map[string]securitysignal.Severity{
	adminaccess.CodeSelfEscalation:     securitysignal.SeverityHigh,
	adminaccess.CodeReservedPermission: securitysignal.SeverityHigh,
	adminaccess.CodeSelfAssignment:     securitysignal.SeverityHigh,
	adminaccess.CodePermissionNotHeld:  securitysignal.SeverityMedium,
	adminaccess.CodeOwnRoleLocked:      securitysignal.SeverityMedium,
	adminaccess.CodeSuperAdminRequired: securitysignal.SeverityMedium,
	adminaccess.CodeCallerUnresolved:   securitysignal.SeverityMedium,
	adminaccess.CodeSetLocked:          securitysignal.SeverityMedium,
}

// uncoveredCodes are the codes with no reviewed severity, or whose registry
// severity differs from the reviewed one.
func uncoveredCodes(t *testing.T, codes []string, reviewed map[string]securitysignal.Severity) []string {
	t.Helper()
	typ, ok := securitysignal.Builtin().Lookup(securitysignal.TypeEscalationRefused)
	if !ok {
		t.Fatal("access.escalation_refused is not registered")
	}
	var out []string
	for _, code := range codes {
		want, ok := reviewed[code]
		got, err := typ.DefaultSeverity(securitysignal.DispositionRejected, code)
		if !ok || err != nil || got != want {
			out = append(out, code)
		}
	}
	sort.Strings(out)
	return out
}

func TestEveryRolePolicyCodeHasAReviewedSeverity(t *testing.T) {
	if missing := uncoveredCodes(t, adminaccess.RoleRefusalCodes(), reviewedEscalationSeverity); len(missing) != 0 {
		t.Fatalf("role policy codes with no reviewed severity row: %v (decide it in the registry, "+
			"internal/securitysignal/taxonomy_v1.go, and add it to reviewedEscalationSeverity)", missing)
	}
	// The fixture: a fake extra code is reported by its name.
	codes := append(adminaccess.RoleRefusalCodes(), "role_fake_new_code")
	if missing := uncoveredCodes(t, codes, reviewedEscalationSeverity); !slices.Equal(missing, []string{"role_fake_new_code"}) {
		t.Fatalf("the coverage check reported %v, want the fake code", missing)
	}
}
