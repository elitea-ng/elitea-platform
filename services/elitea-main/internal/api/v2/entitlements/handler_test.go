package entitlements

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

type fakeStore struct {
	grants     []domain.Grant
	audits     []repos.EntitlementExportAudit
	auditFails bool
	filter     repos.EntitlementFilter
	limit      int
	offset     int
}

func (f *fakeStore) Stream(_ context.Context, filter repos.EntitlementFilter,
	before func(int) error, emit func(domain.Grant) error) error {
	f.filter = filter
	if err := before(len(f.grants)); err != nil {
		return err
	}
	for _, grant := range f.grants {
		if err := emit(grant); err != nil {
			return err
		}
	}
	return nil
}

func (f *fakeStore) Page(_ context.Context, filter repos.EntitlementFilter, limit, offset int) ([]domain.Grant, int, error) {
	f.filter, f.limit, f.offset = filter, limit, offset
	return f.grants, 42, nil
}

func (f *fakeStore) RecordExport(_ context.Context, record repos.EntitlementExportAudit) error {
	if f.auditFails {
		return errors.New("down")
	}
	f.audits = append(f.audits, record)
	return nil
}

var alpha = objectids.ProjectIDFromTestNumber(3)

func fixtureStore() *fakeStore {
	return &fakeStore{grants: []domain.Grant{
		{UserID: objectids.UserIDFromTestNumber(7), UserName: "a@x.io", DisplayName: "Smith, \"J\"\nJr", UserActive: true,
			ScopeType: "project", ScopeID: alpha.String(), ScopeName: "Alpha", ProjectID: alpha, ScopeActive: true,
			Role: "admin", RoleID: objectids.RoleIDFromTestNumber(9), Capability: "publish_agents",
			Permissions: []string{"models.applications.publish.post"}, GrantedVia: "role"},
		{UserID: objectids.UserIDFromTestNumber(7), UserName: "a@x.io", DisplayName: "Smith", UserActive: true,
			ScopeType: "platform", ScopeID: "administration", ScopeName: "Platform (administration)", ScopeActive: true,
			Role: "viewer", RoleID: objectids.RoleIDFromTestNumber(7), GrantedVia: "role"},
	}}
}

func serve(store Store, target string, user *auth.User) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Get(AdminPath, NewHandler(store).Export)
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if user != nil {
		request = request.WithContext(auth.ContextWithUser(request.Context(), *user))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

var operator = &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), Email: "ops@x.io"}

func TestCSVExportStreamsQuotedRowsAndIsAudited(t *testing.T) {
	store := fixtureStore()
	recorder := serve(store, "/entitlements?format=csv&project_id="+alpha.String(), operator)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "text/csv; charset=utf-8", recorder.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="entitlements.csv"`, recorder.Header().Get("Content-Disposition"))
	require.Equal(t, "2", recorder.Header().Get(RowsHeader))
	require.Equal(t, alpha, store.filter.ProjectID)

	body := recorder.Body.String()
	require.True(t, strings.HasPrefix(body, strings.Join(domain.CSVHeader, ",")+"\r\n"))
	require.Contains(t, body, "\"Smith, \"\"J\"\"\r\nJr\"")
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 3)
	require.Equal(t, "Smith, \"J\"\nJr", records[1][2]) // a reader folds CRLF in a field
	require.Equal(t, []string{"00000000-0000-0000-0000-000000000007", "a@x.io", "Smith", "true", "platform", "administration",
		"Platform (administration)", "", "true", "viewer", "", "", "role"}, records[2])

	require.Equal(t, []repos.EntitlementExportAudit{{UserID: objectids.UserIDFromTestNumber(1), Actor: "ops@x.io", Format: "csv", Rows: 2, Route: AdminPath}},
		store.audits)
}

func TestJSONExportPagesAndIsAudited(t *testing.T) {
	store := fixtureStore()
	recorder := serve(store, "/entitlements?limit=2&offset=4&user_id=00000000-0000-0000-0000-000000000007", operator)
	require.Equal(t, http.StatusOK, recorder.Code)
	var body struct {
		Total int     `json:"total"`
		Rows  []Grant `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, 42, body.Total)
	require.Len(t, body.Rows, 2)
	require.Nil(t, body.Rows[1].Capability)
	require.Nil(t, body.Rows[1].ProjectID)
	require.Equal(t, []string{}, body.Rows[1].Permissions)
	require.Equal(t, 2, store.limit)
	require.Equal(t, 4, store.offset)
	require.Equal(t, objectids.UserIDFromTestNumber(7), store.filter.UserID)
	require.Equal(t, "json", store.audits[0].Format)
	require.Equal(t, 2, store.audits[0].Rows)
}

func TestExportRefusals(t *testing.T) {
	store := fixtureStore()
	require.Equal(t, http.StatusBadRequest, serve(store, "/entitlements?format=xml", operator).Code)
	require.Equal(t, http.StatusBadRequest, serve(store, "/entitlements?user_id=0", operator).Code)
	require.Equal(t, http.StatusBadRequest, serve(store, "/entitlements?limit=501", operator).Code)
	require.Equal(t, http.StatusUnauthorized, serve(store, "/entitlements", nil).Code)
	require.Equal(t, http.StatusServiceUnavailable, serve(nil, "/entitlements", operator).Code)

	// An export the audit trail cannot record leaves no row.
	store.auditFails = true
	for _, target := range []string{"/entitlements?format=csv", "/entitlements"} {
		recorder := serve(store, target, operator)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, target)
		require.NotContains(t, recorder.Body.String(), "a@x.io")
		require.Empty(t, recorder.Header().Get(RowsHeader))
	}
}

/* ── the access review sets (ADR-0059 R4.3, issue 2549) ─────────────────── */

type fakeReviewStore struct {
	rows       map[string][]domain.AccessReviewRow
	audits     []repos.AccessReviewAudit
	auditFails bool
	query      repos.AccessReviewQuery
}

func (f *fakeReviewStore) StreamAccessReview(_ context.Context, query repos.AccessReviewQuery,
	before func(map[string]int) error, emit func(string, domain.AccessReviewRow) error) error {
	f.query = query
	counts := map[string]int{}
	for _, set := range query.Sets {
		counts[set] = len(f.rows[set])
	}
	if err := before(counts); err != nil {
		return err
	}
	for _, set := range query.Sets {
		for _, row := range f.rows[set] {
			if err := emit(set, row); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *fakeReviewStore) RecordAccessReview(_ context.Context, record repos.AccessReviewAudit) error {
	if f.auditFails {
		return errors.New("down")
	}
	f.audits = append(f.audits, record)
	return nil
}

func reviewFixture() *fakeReviewStore {
	since := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	granter, email, source := objectids.UserIDFromTestNumber(3), "granter@x.io", "console"
	name, outcome := "audit-reader", "justified"
	return (&fakeReviewStore{rows: map[string][]domain.AccessReviewRow{
		domain.SetRoleHolders: {domain.RoleHolder{UserID: objectids.UserIDFromTestNumber(7), UserName: "=Holder", UserEmail: "h@x.io", UserActive: true,
			RoleName: "admin", Since: &since, GrantedByID: &granter, GrantedByEmail: &email, Source: &source}},
		domain.SetRoleHistory: {domain.RoleChange{ID: objectids.V4FromTestNumber[objectids.ObjectID](1), OccurredAt: since, UserID: objectids.UserIDFromTestNumber(7), RoleName: "admin",
			RoleMode: "administration", Action: "granted", ActorUserID: &granter, Source: "console"}},
		domain.SetTokens: {domain.AdminToken{ID: objectids.TokenIDFromTestNumber(31), Name: &name, OwnerID: objectids.UserIDFromTestNumber(7), OwnerEmail: "h@x.io",
			AdminAccess: "inherit", AdminScopes: []string{}}},
		// No elevation row: an empty set is still an empty array.
		// The elevation is added by withOutcome.
		domain.SetElevations: {},
	}}).withOutcome(outcome)
}

// withOutcome adds one reviewed elevation.
func (f *fakeReviewStore) withOutcome(outcome string) *fakeReviewStore {
	reviewer := objectids.UserIDFromTestNumber(9)
	f.rows[domain.SetElevations] = []domain.AccessReviewRow{domain.Elevation{ID: "e1", UserID: objectids.UserIDFromTestNumber(7), RequesterUserID: objectids.UserIDFromTestNumber(7),
		Path: "self", ReasonCode: "incident", RequestedAt: time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC),
		ReviewOutcome: &outcome, ReviewedByUserID: &reviewer}}
	return f
}

func serveReview(store AccessReviewStore, target string, user *auth.User) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	handler := NewAccessReviewHandler(store)
	handler.now = func() time.Time { return time.Date(2026, 2, 1, 8, 0, 0, 0, time.UTC) }
	router.Get(AccessReviewPath, handler.Export)
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if user != nil {
		request = request.WithContext(auth.ContextWithUser(request.Context(), *user))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

var auditor = &auth.User{ID: objectids.UserIDFromTestNumber(9).String(), UserID: objectids.UserIDFromTestNumber(9).String(), Email: "auditor@x.io", CredentialKind: auth.CredentialKindSession}

func TestAccessReviewJSONCarriesEverySetAndIsAudited(t *testing.T) {
	store := reviewFixture()
	recorder := serveReview(store, AccessReviewPath+"?from=2026-01-01&to=2026-02-01T00:00:00Z", auditor)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "application/json", recorder.Header().Get("Content-Type"))
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))

	var body struct {
		GeneratedAt string              `json:"generated_at"`
		Period      map[string]string   `json:"period"`
		Sets        []string            `json:"sets"`
		Counts      map[string]int      `json:"counts"`
		RoleHolders []domain.RoleHolder `json:"role_holders"`
		RoleHistory []domain.RoleChange `json:"role_history"`
		Tokens      []domain.AdminToken `json:"tokens"`
		Elevations  []domain.Elevation  `json:"elevations"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body), recorder.Body.String())
	require.Equal(t, "2026-02-01T08:00:00Z", body.GeneratedAt)
	require.Equal(t, map[string]string{"from": "2026-01-01T00:00:00Z", "to": "2026-02-01T00:00:00Z"}, body.Period)
	require.Equal(t, domain.AccessReviewSets, body.Sets)
	require.Equal(t, map[string]int{"role_holders": 1, "role_history": 1, "tokens": 1, "elevations": 1}, body.Counts)
	require.Len(t, body.RoleHistory, 1)
	require.Len(t, body.Tokens, 1)
	require.Len(t, body.Elevations, 1)
	require.Equal(t, "justified", *body.Elevations[0].ReviewOutcome)
	require.Contains(t, recorder.Body.String(), `"role_holders":[{"user_id":"00000000-0000-0000-0000-000000000007"`)

	require.Len(t, store.audits, 1)
	audit := store.audits[0]
	require.Equal(t, objectids.UserIDFromTestNumber(9), audit.UserID)
	require.Equal(t, "json", audit.Format)
	require.Equal(t, domain.AccessReviewSets, audit.Sets)
	require.Equal(t, body.Counts, audit.Counts)
	require.Equal(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), audit.Period.From)
	require.Equal(t, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), audit.Period.To)
	require.Equal(t, "session", audit.CredentialKind)
	require.Equal(t, AccessReviewPath, audit.Route)
	require.Equal(t, store.query.Period, audit.Period)
}

func TestAccessReviewJSONWritesAnEmptySetAsAnEmptyArray(t *testing.T) {
	store := reviewFixture()
	store.rows[domain.SetRoleHistory] = nil
	store.rows[domain.SetElevations] = nil
	recorder := serveReview(store, AccessReviewPath+"?sets=elevations,role_history", auditor)
	require.Equal(t, http.StatusOK, recorder.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body), recorder.Body.String())
	require.Equal(t, []any{}, body["role_history"])
	require.Equal(t, []any{}, body["elevations"])
	require.NotContains(t, body, "tokens")
	require.Equal(t, []string{domain.SetRoleHistory, domain.SetElevations}, store.query.Sets)
}

func TestAccessReviewCSVCarriesOneSetEachAndIsAudited(t *testing.T) {
	for _, set := range domain.AccessReviewSets {
		store := reviewFixture()
		recorder := serveReview(store, AccessReviewPath+"?format=csv&sets="+set, auditor)
		require.Equal(t, http.StatusOK, recorder.Code, set)
		require.Equal(t, "text/csv; charset=utf-8", recorder.Header().Get("Content-Type"))
		require.Equal(t, `attachment; filename="access-review-`+set+`.csv"`, recorder.Header().Get("Content-Disposition"))
		require.Equal(t, "1", recorder.Header().Get(AccessReviewRowsHeader))
		records, err := csv.NewReader(strings.NewReader(recorder.Body.String())).ReadAll()
		require.NoError(t, err)
		require.Len(t, records, 2, set)
		require.Equal(t, domain.AccessReviewHeaders[set], records[0])
		require.Len(t, records[1], len(records[0]), set)
		require.Equal(t, []string{set}, store.audits[0].Sets)
		require.Equal(t, "csv", store.audits[0].Format)
	}
	// A cell a spreadsheet would evaluate is defused.
	store := reviewFixture()
	body := serveReview(store, AccessReviewPath+"?format=csv&sets=role_holders", auditor).Body.String()
	require.Contains(t, body, ",'=Holder,")
}

func TestAccessReviewCarriesNoSecretAndNoFreeText(t *testing.T) {
	// The closed vocabularies: a code, never the text a person typed.
	reasonCodes := map[string]bool{"reason_code": true, "denial_reason_code": true, "end_reason": true}
	for set, header := range domain.AccessReviewHeaders {
		for _, column := range header {
			for _, banned := range []string{"uuid", "secret", "digest", "note", "reason"} {
				if banned == "reason" && reasonCodes[column] {
					continue
				}
				require.NotContains(t, column, banned, "set %s column %s", set, column)
			}
		}
	}
	for _, row := range []any{domain.RoleHolder{}, domain.RoleChange{}, domain.AdminToken{}, domain.Elevation{}} {
		encoded, err := json.Marshal(row)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(encoded, &fields))
		for field := range fields {
			for _, banned := range []string{"uuid", "secret", "digest", "note", "reason"} {
				if banned == "reason" && reasonCodes[field] {
					continue
				}
				require.NotContains(t, field, banned, "%T field %s", row, field)
			}
		}
	}
}

func TestAccessReviewRefusals(t *testing.T) {
	store := reviewFixture()
	for _, target := range []string{
		"?format=xml", "?sets=passwords", "?format=csv", "?format=csv&sets=tokens,elevations",
		"?from=yesterday", "?from=2026-02-01&to=2026-01-01", "?from=2026-01-02&to=2026-01-01",
		"?from=2026-01-01T00:00:00Z&to=2026-01-01T00:00:00Z",
	} {
		require.Equal(t, http.StatusBadRequest, serveReview(store, AccessReviewPath+target, auditor).Code, target)
	}
	require.Equal(t, http.StatusUnauthorized, serveReview(store, AccessReviewPath, nil).Code)
	require.Equal(t, http.StatusServiceUnavailable, serveReview(nil, AccessReviewPath, auditor).Code)
	require.Empty(t, store.audits)

	// An export the audit trail cannot record leaves no row.
	store.auditFails = true
	for _, target := range []string{"?format=csv&sets=role_holders", ""} {
		recorder := serveReview(store, AccessReviewPath+target, auditor)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, target)
		require.NotContains(t, recorder.Body.String(), "h@x.io")
		require.Empty(t, recorder.Header().Get(AccessReviewRowsHeader))
	}
}

// A date in `to` is the last day of the period, included; an RFC 3339 time is
// the first instant after it.
func TestAccessReviewDateToIncludesTheLastDay(t *testing.T) {
	for raw, want := range map[string]string{
		"2026-01-31":           "2026-02-01T00:00:00Z",
		"2026-12-31":           "2027-01-01T00:00:00Z",
		"2026-02-01T00:00:00Z": "2026-02-01T00:00:00Z",
	} {
		recorder := serveReview(reviewFixture(), AccessReviewPath+"?from=2026-01-01&to="+raw, auditor)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		var body struct {
			Period map[string]string `json:"period"`
		}
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body), recorder.Body.String())
		require.Equal(t, want, body.Period["to"], raw)
	}
	// One day is a period.
	require.Equal(t, http.StatusOK, serveReview(reviewFixture(), AccessReviewPath+"?from=2026-01-01&to=2026-01-01", auditor).Code)
}

// Text that is not a project GUID filters like a GUID that names no project:
// the export is empty, never a 400 and never "no filter".
func TestAProjectFilterThatIsNotAGUIDIsNotNoFilter(t *testing.T) {
	for _, raw := range []string{"3", "alpha", "00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000"} {
		store := fixtureStore()
		recorder := serve(store, "/entitlements?format=csv&project_id="+raw, operator)
		require.Equal(t, http.StatusOK, recorder.Code, raw)
		require.False(t, store.filter.ProjectID.IsZero(), raw)
		require.NotEqual(t, alpha, store.filter.ProjectID, raw)
		require.False(t, store.filter.ProjectID.Valid() && store.filter.ProjectID[6]>>4 == 4, raw)
	}
}
