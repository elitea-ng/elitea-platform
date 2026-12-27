package adminaccess_test

// The Access history route without a database (ADR-0059 R3.17, issue 2621):
// its gate over each built-in role, its registry entry and separation matrix
// row, the query it accepts, the merge and cursor of the registered sources,
// and who may read an elevation's reason text. The generated queries and the
// real writers are history_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// fakeHistory is a source over entries it holds newest first, with numeric
// ids. It pages them as the interface says.
type fakeHistory struct {
	kind    string
	entries []console.HistoryEntry
	noRole  bool
	err     error
	filters *[]console.HistoryFilter
}

func (f fakeHistory) Kind() string { return f.kind }
func (f fakeHistory) Matches(filter console.HistoryFilter) bool {
	return !f.noRole || filter.Role == nil
}
func (f fakeHistory) ValidID(id string) bool { _, err := strconv.Atoi(id); return err == nil }

func (f fakeHistory) Count(_ context.Context, filter console.HistoryFilter) (int64, error) {
	if f.filters != nil {
		*f.filters = append(*f.filters, filter)
	}
	return int64(len(f.entries)), f.err
}

func (f fakeHistory) Page(_ context.Context, _ console.HistoryFilter, bound console.HistoryBound, limit int) ([]console.HistoryEntry, error) {
	page := []console.HistoryEntry{}
	for _, entry := range f.entries {
		id, _ := strconv.Atoi(entry.ID)
		last, _ := strconv.Atoi(bound.ID)
		below := bound.Open || entry.At.Before(bound.At) ||
			(entry.At.Equal(bound.At) && (bound.AllAt || id < last))
		if below && len(page) < limit {
			page = append(page, entry)
		}
	}
	return page, f.err
}

func fakeEntries(kind string, atAndID ...int) []console.HistoryEntry {
	entries := []console.HistoryEntry{}
	for i := 0; i+1 < len(atAndID); i += 2 {
		id := strconv.Itoa(atAndID[i+1])
		entries = append(entries, console.HistoryEntry{
			At: ledgerClock.Add(time.Duration(atAndID[i]) * time.Minute), ID: id,
			Body: map[string]string{"kind": kind, "id": id},
		})
	}
	return entries
}

// historyRouter mounts the route behind the gate internal/api/router.go gives
// the Access reads, over the directory's role sets.
func historyRouter(d *directory, handler *console.HistoryHandler) http.Handler {
	r := chi.NewRouter()
	handler.Register(r, middleware.RequireCentralPermissions(d, auth.PermissionModeAdministration,
		registry.AccessRolesView, registry.AdminAuthUsers, registry.ModesUsers))
	return r
}

func readHistory(t *testing.T, h http.Handler, user auth.User, query string) (int, historyPageView) {
	t.Helper()
	rec := call(t, h, user, http.MethodGet, console.AccessHistoryPath+"?"+query, "")
	var page historyPageView
	if rec.Code == http.StatusOK {
		var raw struct {
			Total      int64               `json:"total"`
			Rows       []map[string]string `json:"rows"`
			NextCursor *string             `json:"next_cursor"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
		page.Total, page.NextCursor = raw.Total, raw.NextCursor
		for _, row := range raw.Rows {
			page.Rows = append(page.Rows, historyEntryView{Kind: row["kind"], ID: json.RawMessage(row["id"])})
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
		}
	}
	return rec.Code, page
}

// Acceptance (issue 2621): a holder of only security_auditor reads the
// history, and a caller without access.roles.view gets 403.
func TestTheAccessHistoryIsForAHolderOfAccessRolesView(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	handler := console.NewHistoryHandler([]console.HistorySource{fakeHistory{kind: console.HistoryKindRoleGrant}}, nil)
	router := historyRouter(d, handler)
	for i, persona := range personas {
		id := objectids.UserIDFromTestNumber(uint64(400 + i))
		d.users[id] = []string{persona}
		want := http.StatusForbidden
		switch persona {
		case registry.RoleSuperAdmin, registry.RoleAdmin, registry.RoleSecurityAuditor:
			want = http.StatusOK
		}
		if status, _ := readHistory(t, router, *session(id), ""); status != want {
			t.Errorf("%s reads the history with %d, want %d", persona, status, want)
		}
	}
	d.users[objectids.UserIDFromTestNumber(500)] = nil
	if status, _ := readHistory(t, router, *session(objectids.UserIDFromTestNumber(500)), ""); status != http.StatusForbidden {
		t.Errorf("a caller with no role reads the history with %d", status)
	}
}

// Acceptance (issue 2621): the route has a registry entry of class read and a
// row of the separation matrix.
func TestTheAccessHistoryRouteHasARegistryEntryAndAMatrixRow(t *testing.T) {
	t.Parallel()
	permission, ok := registry.Lookup(registry.AccessRolesView)
	if !ok || permission.Class != registry.ClassRead {
		t.Fatalf("access.roles.view = %+v %v, want a registered read permission", permission, ok)
	}
	route := "GET /api/v2/admin" + console.AccessHistoryPath
	if !slices.Contains(registry.AdministrationSurface(), route) {
		t.Errorf("%s is not on the administration surface", route)
	}
	matrix, err := os.ReadFile("../../testdata/separation_matrix.txt")
	if err != nil {
		t.Fatal(err)
	}
	// super_admin admin llm_manager project_administrator security_auditor
	// emergency_access, elevated admin, elevated super_admin, mcp, the admin assistant, class.
	want := "allowed allowed refused refused allowed refused allowed allowed allowed allowed read " + route + " -"
	for _, line := range strings.Split(string(matrix), "\n") {
		if strings.HasSuffix(line, route+" -") {
			if got := strings.Join(strings.Fields(line), " "); got != want {
				t.Fatalf("matrix row = %q, want %q", got, want)
			}
			return
		}
	}
	t.Fatalf("the separation matrix has no row for %s", route)
}

func TestTheAccessHistoryMergesItsSourcesAndPagesByCursor(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(1)] = []string{registry.RoleSecurityAuditor}
	sources := []console.HistorySource{
		fakeHistory{kind: console.HistoryKindRoleGrant, entries: fakeEntries("role_grant", 9, 2, 5, 1)},
		fakeHistory{kind: console.HistoryKindElevation, entries: fakeEntries("elevation", 5, 7), noRole: true},
		fakeHistory{kind: console.HistoryKindCentralOverride, noRole: true,
			entries: fakeEntries("central_override", 10, 5, 5, 4, 5, 3)},
	}
	router := historyRouter(d, console.NewHistoryHandler(sources, nil))
	// At minute 5: the sources in their order, then the larger id first.
	want := []string{"central_override 5", "role_grant 2", "role_grant 1", "elevation 7",
		"central_override 4", "central_override 3"}
	for _, limit := range []string{"1", "2", "5", "6"} {
		got, query := []string{}, url.Values{"limit": {limit}}
		for range len(want) + 1 {
			status, page := readHistory(t, router, *session(objectids.UserIDFromTestNumber(1)), query.Encode())
			if status != http.StatusOK || page.Total != int64(len(want)) {
				t.Fatalf("limit %s: %d total %d", limit, status, page.Total)
			}
			for _, row := range page.Rows {
				got = append(got, row.Kind+" "+string(row.ID))
			}
			if page.NextCursor == nil {
				break
			}
			query.Set("cursor", *page.NextCursor)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("pages of %s = %v, want %v", limit, got, want)
		}
	}
	// A kind reads its source only; a role filter leaves out the kinds with
	// no role.
	for query, total := range map[string]int64{"kind=elevation": 1, "role=admin": 2, "role=admin&kind=elevation": 0} {
		if _, page := readHistory(t, router, *session(objectids.UserIDFromTestNumber(1)), query); page.Total != total || int64(len(page.Rows)) != total {
			t.Errorf("%s = %d %v, want %d rows", query, page.Total, page.Rows, total)
		}
	}
	// Past the end of the list an offset answers an empty page.
	if _, page := readHistory(t, router, *session(objectids.UserIDFromTestNumber(1)), "offset=40"); len(page.Rows) != 0 || page.NextCursor != nil {
		t.Errorf("offset past the end = %+v", page)
	}
}

func TestTheAccessHistoryRefusesAQueryItCannotAnswer(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(1)] = []string{registry.RoleSecurityAuditor}
	router := historyRouter(d, console.NewHistoryHandler(
		[]console.HistorySource{fakeHistory{kind: console.HistoryKindRoleGrant}}, nil))
	for _, query := range []string{
		"limit=0", "limit=201", "limit=x", "offset=-1", "offset=10001", "user_id=0", "user_id=x",
		"kind=everything", "from=yesterday", "to=2026-11-01",
		"from=2026-11-02T00:00:00Z&to=2026-11-01T00:00:00Z",
		"cursor=nonsense", "cursor=1.elevation.2", "cursor=1.role_grant.x", "cursor=x.role_grant.1",
		"cursor=1.role_grant.1&offset=1",
		// Instants no entry has, and the database cannot hold.
		"cursor=9223372036854775807.role_grant.1", "cursor=-9223372036854775808.role_grant.1",
	} {
		if status, _ := readHistory(t, router, *session(objectids.UserIDFromTestNumber(1)), query); status != http.StatusBadRequest {
			t.Errorf("?%s = %d, want 400", query, status)
		}
	}
	if status, _ := readHistory(t, router, *session(objectids.UserIDFromTestNumber(1)),
		"limit=200&offset=10000&user_id=00000000-0000-0000-0000-000000000003&kind=role_grant&from=2026-11-01T00:00:00Z&to=2026-11-01T00:00:00Z"); status != http.StatusOK {
		t.Errorf("an accepted query = %d, want 200", status)
	}

	failing := historyRouter(d, console.NewHistoryHandler(
		[]console.HistorySource{fakeHistory{kind: console.HistoryKindRoleGrant, err: errors.New("down")}}, nil))
	if status, _ := readHistory(t, failing, *session(objectids.UserIDFromTestNumber(1)), ""); status != http.StatusInternalServerError {
		t.Errorf("a source that fails = %d, want 500", status)
	}
	empty := historyRouter(d, console.NewHistoryHandler(console.NewPostgresHistorySources(nil, nil), nil))
	if status, _ := readHistory(t, empty, *session(objectids.UserIDFromTestNumber(1)), ""); status != http.StatusServiceUnavailable {
		t.Errorf("no source = %d, want 503", status)
	}
}

// The filter tells the elevation source whether it may carry the reason text:
// only a browser session of a standing holder of access.breakglass.review.
func TestOnlyAStandingReviewerSessionAsksForElevationReasonText(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(1)] = []string{registry.RoleSecurityAuditor}
	form := *session(objectids.UserIDFromTestNumber(1))
	form.CredentialKind, form.BrowserSessionRef = auth.CredentialKindForm, 9
	browser := *session(objectids.UserIDFromTestNumber(1))
	browser.BrowserSessionRef = 8
	sealed := browser
	sealed.CredentialKind = auth.CredentialKindSealed
	token := browser
	token.CredentialKind, token.BrowserSessionRef, token.TokenID = auth.CredentialKindToken, 0, "00000000-0000-0000-0000-000000000005"
	holder := func(_ context.Context, userID objectids.UserID, permission string) (bool, error) {
		return userID == objectids.UserIDFromTestNumber(1) && permission == registry.AccessBreakglassReview, nil
	}
	nobody := func(context.Context, objectids.UserID, string) (bool, error) { return false, nil }
	for name, test := range map[string]struct {
		caller auth.User
		holds  console.StandingPermissionReader
		want   bool
	}{
		"a browser session of a reviewer": {browser, holder, true},
		"a form session of a reviewer":    {form, holder, true},
		"a session of a non-reviewer":     {browser, nobody, false},
		"a sealed session":                {sealed, holder, false},
		"a token":                         {token, holder, false},
		"no reader":                       {browser, nil, false},
	} {
		var filters []console.HistoryFilter
		handler := console.NewHistoryHandler([]console.HistorySource{
			fakeHistory{kind: console.HistoryKindElevation, filters: &filters},
		}, test.holds)
		r := chi.NewRouter()
		handler.Register(r, func(next http.Handler) http.Handler { return next })
		if status, _ := readHistory(t, r, test.caller, ""); status != http.StatusOK {
			t.Fatalf("%s: %d", name, status)
		}
		if len(filters) != 1 || filters[0].ElevationReason != test.want {
			t.Errorf("%s: filters = %+v, want ElevationReason %v", name, filters, test.want)
		}
	}
}
