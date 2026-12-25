package securitysignal_test

// The tenant-scope property over the signal notifications (ADR-0058
// decision 9; E0.18, issue 2644): the dispatcher runs over the same seeded
// fixture with one route that names every principal, and what each
// recipient gets, on the bell read route and in the e-mail the dispatcher
// hands its mailer, goes through the read routes' checks (the token search
// and the project_id check). The recipient scope (notify/scope.go): a holder
// of the central view gets every partition; anyone else only the signals of
// a project in which they hold security.signals.project.view, and nothing of
// the platform partition.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	notificationsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/mailer"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

// tsRecipient is a principal as a real account the dispatcher can reach.
type tsRecipient struct {
	tsPrincipal
	email string
}

func (r tsRecipient) bellToken() string { return "tenant-scope-bell-" + r.name }

// tsRecipients creates the four principals as accounts: the platform viewer
// holds the central view (an administration role), each project viewer a
// project role holding security.signals.project.view in its project, the
// last nothing.
func tsRecipients(t *testing.T, f *tsFixture) []tsRecipient {
	t.Helper()
	ctx := context.Background()
	var out []tsRecipient
	for i, p := range tsPrincipals {
		r := tsRecipient{tsPrincipal: p, email: fmt.Sprintf("ts-recipient-%d-%s@tenant-scope.example", f.seed%100000, p.name)}
		// Fixed ids next to the fixture's people (2093010001...): each seed
		// gets a fresh database from LedgerPoolForTest, so they never
		// collide.
		r.userID = objectids.UserIDFromTestNumber(uint64(2093020001 + i))
		if _, err := f.pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, $2, $3)`,
			r.userID, r.email, "Tenant scope "+p.name); err != nil {
			t.Fatalf("create %s: %v", p.name, err)
		}
		switch {
		case p.central:
			tag, err := f.pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = 'security_auditor' AND mode = 'administration'`, r.userID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("give %s the central view: %v", p.name, err)
			}
		case p.project != 0:
			tsGrantProjectView(t, f.pool, r.userID, p.project)
		}
		out = append(out, r)
	}
	return out
}

func tsGrantProjectView(t *testing.T, pool *pgxpool.Pool, user objectids.UserID, project int64) {
	t.Helper()
	ctx := context.Background()
	guid := objectids.ProjectIDFromTestNumber(uint64(project))
	dbtest.On(pool).CreateProject(t, guid, "tenant-scope-"+strconv.FormatInt(project, 10))
	var role objectids.RoleID
	if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'signal_viewer_' || $2::uuid::text) RETURNING id`,
		guid, user).Scan(&role); err != nil {
		t.Fatalf("create the viewer role in %d: %v", project, err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, $2, $3)`,
		guid, role, adminaccess.SecuritySignalsProjectView); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, $3)`,
		guid, user, role); err != nil {
		t.Fatal(err)
	}
}

// tsMailer is the dispatcher's mailer: it keeps every notice by address.
type tsMailer struct {
	mu      sync.Mutex
	notices map[string][]mailer.SignalNotice
}

func (m *tsMailer) SendSignalNotice(_ context.Context, to string, n mailer.SignalNotice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.notices == nil {
		m.notices = map[string][]mailer.SignalNotice{}
	}
	m.notices[to] = append(m.notices[to], n)
	return nil
}

func (m *tsMailer) SendSignalDigest(context.Context, string, mailer.SignalDigest) error { return nil }

// tsAllProjects is a deliberately wrong recipient scope: every project.
type tsAllProjects struct{}

func (tsAllProjects) HoldsProjectView(context.Context, objectids.UserID, objectids.ProjectID) (bool, error) {
	return true, nil
}

// tsDispatch creates the route to every recipient (every severity and
// confidence, floor and derived types, bell and e-mail) and runs the
// dispatcher until a pass has nothing left. It answers the route's id.
func tsDispatch(t *testing.T, f *tsFixture, recipients []tsRecipient, views notify.ProjectViews, m notify.Mailer) objectids.ObjectID {
	t.Helper()
	ctx := context.Background()
	var users []objectids.UserID
	for _, r := range recipients {
		users = append(users, r.userID)
	}
	route, err := notify.NewStore(f.pool).CreateRoute(ctx, notify.Route{
		Name: "tenant scope", Enabled: true,
		MinSeverity: securitysignal.SeverityInfo, MinConfidence: securitysignal.ConfidenceLow,
		IncludeFloorTypes: true, IncludeDerived: true,
		Recipients:     notify.Recipients{Kind: notify.RecipientUsers, UserIDs: users},
		Channels:       []notify.Channel{notify.ChannelBell, notify.ChannelEmail},
		RateCapPerHour: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := notify.NewDispatcher(notify.DispatcherConfig{DB: f.pool, Mailer: m, ProjectViews: views})
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		res, err := d.RunOnce(ctx)
		if err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		if res.Notified == 0 && res.Email.Sent == 0 && res.Email.Queued == 0 {
			return route.ID
		}
	}
	t.Fatal("the dispatcher still had work after 20 passes")
	return objectids.ObjectID{}
}

// tsBellAuth authenticates the bell read route: a bearer token names a
// recipient, who may list their notifications in any project.
type tsBellAuth struct{ recipients []tsRecipient }

func (a tsBellAuth) ValidateToken(_ context.Context, token string) (auth.User, error) {
	for _, r := range a.recipients {
		if token == r.bellToken() {
			id := r.userID.String()
			return auth.User{ID: id, UserID: id, Email: r.email, AuthType: "token"}, nil
		}
	}
	return auth.User{}, fmt.Errorf("tenant scope: unknown token")
}

func (tsBellAuth) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	return user, nil
}

func (tsBellAuth) ResolvePermissions(_ context.Context, user auth.User, _, _ string) (auth.PermissionResolution, error) {
	id, err := objectids.ParseUserID(user.ID)
	if err != nil {
		return auth.PermissionResolution{}, err
	}
	return auth.PermissionResolution{UserID: id,
		Permissions: []string{notificationsapi.CurrentNotificationsListPermission}}, nil
}

// signalIDsIn collects every string under a signal_id key.
func signalIDsIn(doc any) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				if s, ok := child.(string); ok && k == "signal_id" {
					out = append(out, s)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
}

// routeDelivered are the signals the route matched, which every recipient
// in scope gets: the central recipient's bell deliveries of the route.
func routeDelivered(t *testing.T, pool *pgxpool.Pool, route objectids.ObjectID, central objectids.UserID) map[string]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT signal_event_id::text FROM elitea_runtime.security_signal_notification_deliveries
 WHERE route_id = $1 AND recipient_user_id = $2 AND channel = 'bell'`, route, central)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// checkNotifications reads each recipient's bell through the read route and
// their e-mails from the mailer, and checks both like a read route's
// answer, then that each recipient got every matched signal of its scope.
func checkNotifications(t *testing.T, f *tsFixture, recipients []tsRecipient, route objectids.ObjectID, m *tsMailer) []string {
	t.Helper()
	authn := tsBellAuth{recipients: recipients}
	bell, err := notificationsapi.NewCurrentNotificationAPIRoute(mustNotificationStore(t, f.pool),
		apimw.AuthConfig{Validator: authn, PrincipalValidator: authn}, authn)
	if err != nil {
		t.Fatal(err)
	}
	var central objectids.UserID
	for _, r := range recipients {
		if r.central {
			central = r.userID
		}
	}
	matched := routeDelivered(t, f.pool, route, central)
	if len(matched) == 0 {
		t.Fatal("the route matched no signal: the property would hold vacuously")
	}
	partitionOf := func(id string) (int64, bool) {
		r, ok := f.byEvent[id]
		return r.partition, ok
	}
	var out []string
	for _, r := range recipients {
		forbidden := f.forbidden(r.tsPrincipal)
		// The bell, through the read route, in a project the caller may
		// open the bell in (any: the list is the caller's own rows).
		project := r.project
		if project == 0 {
			project = tsProjectA
		}
		target := fmt.Sprintf("/api/v2/notifications/notifications/prompt_lib/%s?limit=1000&event_type=security_signal", tsID(project).String())
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("Authorization", "Bearer "+r.bellToken())
		rec := httptest.NewRecorder()
		bell.ServeHTTP(rec, req)
		what := fmt.Sprintf("%s bell", r.name)
		if rec.Code != http.StatusOK {
			out = append(out, fmt.Sprintf("%s: %d %s", what, rec.Code, rec.Body.String()))
			continue
		}
		out = append(out, checkPayload(what, r.tsPrincipal, forbidden, rec.Body.Bytes())...)
		var doc any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			out = append(out, fmt.Sprintf("%s: not JSON: %v", what, err))
			continue
		}
		got := map[string]bool{}
		for _, id := range signalIDsIn(doc) {
			got[id] = true
			if p, ok := partitionOf(id); ok && !r.sees(p) {
				out = append(out, fmt.Sprintf("%s: signal %s of partition %d", what, id, p))
			}
		}
		for id := range matched {
			if p, ok := partitionOf(id); ok && r.sees(p) && !got[id] {
				out = append(out, fmt.Sprintf("%s: lacks signal %s of partition %d, which the route matched", what, id, p))
			}
		}

		// The e-mails the dispatcher handed the mailer.
		m.mu.Lock()
		notices := slices.Clone(m.notices[r.email])
		m.mu.Unlock()
		for _, n := range notices {
			what := fmt.Sprintf("%s e-mail %s", r.name, n.EventID)
			body, _ := json.Marshal(n)
			out = append(out, checkPayload(what, r.tsPrincipal, forbidden, body)...)
			if !r.sees(numberOfTestProject(n.ProjectID)) {
				out = append(out, fmt.Sprintf("%s: names project %s, a partition the recipient does not see", what, n.ProjectID))
			}
			if p, ok := partitionOf(n.EventID); ok && !r.sees(p) {
				out = append(out, fmt.Sprintf("%s: a signal of partition %d", what, p))
			}
		}
		if r.central || r.project != 0 {
			want := 0
			for id := range matched {
				if p, ok := partitionOf(id); ok && r.sees(p) {
					want++
				}
			}
			if want > 0 && len(notices) == 0 {
				out = append(out, fmt.Sprintf("%s e-mail: none of the %d matched signals of its scope", r.name, want))
			}
		}
	}
	return out
}

func mustNotificationStore(t *testing.T, pool *pgxpool.Pool) *repos.CurrentNotificationRepository {
	t.Helper()
	store, err := repos.NewCurrentNotificationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// The property over the notifications, for each seed: the bell and the
// e-mail of every recipient hold only what the recipient's scope allows,
// and every matched signal of that scope.
func TestTenantScopeOverTheSignalNotifications(t *testing.T) {
	forEachTenantScopeSeed(t, func(t *testing.T, seed uint64) {
		f := newTenantScopeFixture(t, seed)
		recipients := tsRecipients(t, f)
		m := &tsMailer{}
		route := tsDispatch(t, f, recipients, notify.ResolverProjectViews{Resolver: legacyrbac.NewPostgresResolver(f.pool)}, m)
		reportViolations(t, fmt.Sprintf("seed %d", seed), checkNotifications(t, f, recipients, route, m))
	})
}

// The property is not vacuous: a recipient scope that answers yes for every
// project sends a project viewer the other project's signals, and the checks
// say so on the bell and in the e-mail.
func TestTenantScopeNotificationPropertyFailsWhenTheScopeIgnoresTheProject(t *testing.T) {
	seed := tenantScopeSeeds(t)[0]
	f := newTenantScopeFixture(t, seed)
	recipients := tsRecipients(t, f)
	m := &tsMailer{}
	route := tsDispatch(t, f, recipients, tsAllProjects{}, m)
	violations := checkNotifications(t, f, recipients, route, m)
	for _, want := range []string{"viewer_a bell: signal ", "viewer_a e-mail "} {
		if !slices.ContainsFunc(violations, func(v string) bool { return strings.HasPrefix(v, want) }) {
			t.Fatalf("a scope-blind dispatcher produced no %q violation; got %d violations:\n%v", want, len(violations), violations)
		}
	}
}
