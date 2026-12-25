package admin_test

// ADR-0058 E2.9 (#2570): an `admin` who tries to add
// security.signals.reidentify to a role is refused by the role policy
// (role_permission_not_held: an admin does not hold it) and the refusal is
// one access.escalation_refused signal in the platform partition, through
// the admin roles route and the real resolver.
//
// security.signals.reidentify is created by E5.1 (#2403) and held by no
// built-in role. Until then the test puts it in the catalogue by granting it
// to a custom role that nobody holds; once E5.1 declares it, the grant is a
// no-op and the test runs against the real catalogue.

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

const reidentifyPermission = "security.signals.reidentify"

type escalationSink struct {
	mu  sync.Mutex
	got []accesssignal.Refusal
}

func (s *escalationSink) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, r)
}

func (s *escalationSink) all() []accesssignal.Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]accesssignal.Refusal(nil), s.got...)
}

func TestAnAdminAddingTheReidentifyPermissionIsRefusedAndSignalled(t *testing.T) {
	env := newEscalationEnvironment(t)
	if _, err := env.pool.Exec(context.Background(), `
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT id, $1 FROM public.auth_core__role WHERE mode = 'administration' AND name = 'empty_role'
ON CONFLICT DO NOTHING`, reidentifyPermission); err != nil {
		t.Fatal(err)
	}
	sink := &escalationSink{}
	router := chi.NewRouter()
	router.Use(accesssignal.Middleware(sink, nil))
	router.Mount("/", env.as(escalationAdmin))

	before := grantsSQL(t, env.pool, "administration", "editor")
	recorder := saveCell(t, router, centralMatrix, reidentifyPermission, "editor", true)
	expectRefusal(t, recorder, adminaccess.CodePermissionNotHeld)
	if after := grantsSQL(t, env.pool, "administration", "editor"); !slices.Equal(before, after) {
		t.Fatalf("the refused grant was written: %v -> %v", before, after)
	}

	got := sink.all()
	if len(got) != 1 {
		t.Fatalf("signals = %+v, want exactly one", got)
	}
	r := got[0]
	if r.Kind != accesssignal.KindEscalationRefused || r.Code != adminaccess.CodePermissionNotHeld ||
		!r.ProjectID.IsZero() || r.UserID != int64(env.ids[escalationAdmin]) || r.Role != "editor" ||
		!slices.Contains(r.Permissions, reidentifyPermission) {
		t.Fatalf("refusal = %+v", r)
	}
	if r.Route != "/m/admin/permissions/{scope}/{mode}" {
		t.Fatalf("route = %q, want the template", r.Route)
	}
}
