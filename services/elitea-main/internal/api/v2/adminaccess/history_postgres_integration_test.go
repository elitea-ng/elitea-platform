package adminaccess_test

// The Access history on PostgreSQL (ADR-0059 R3.17, issue 2621): the route
// over the real role grant writer (shared 0260), the elevation ledger (0269)
// and the admin audit recorder (centry.audit_events with 0268), through the
// registered sources and their generated queries.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type historyHarness struct{ *reviewHarness }

func newHistoryHarness(t *testing.T) historyHarness {
	t.Helper()
	return historyHarness{newReviewHarness(t)}
}

func (h historyHarness) router(t *testing.T) http.Handler {
	t.Helper()
	settings := func(ctx context.Context) (platformconfig.BreakGlassSettings, error) {
		return platformconfig.DefaultBreakGlassSettings(), nil
	}
	pass := func(next http.Handler) http.Handler { return next }
	r := chi.NewRouter()
	console.NewHistoryHandler(
		console.NewPostgresHistorySources(h.pool, settings),
		func(ctx context.Context, userID objectids.UserID, permission string) (bool, error) {
			return registry.HoldsStandingPermission(ctx, h.pool, userID, permission)
		},
	).Register(r, pass)
	return r
}

type historyEntryView struct {
	Kind           string               `json:"kind"`
	ID             json.RawMessage      `json:"id"`
	OccurredAt     time.Time            `json:"occurred_at"`
	UserID         *objectids.UserID    `json:"user_id"`
	RoleName       string               `json:"role_name"`
	Action         string               `json:"action"`
	ActorUserID    *objectids.UserID    `json:"actor_user_id"`
	ActorEmail     *string              `json:"actor_email"`
	Source         *string              `json:"source"`
	CredentialKind *string              `json:"credential_kind"`
	ProjectID      *objectids.ProjectID `json:"project_id"`
	ReasonCode     *string              `json:"reason_code"`
	Reason         *string              `json:"reason"`
	State          string               `json:"state"`
	Path           string               `json:"path"`
	StartedAt      *time.Time           `json:"started_at"`
	EndedAt        *time.Time           `json:"ended_at"`
	ReviewState    *string              `json:"review_state"`
}

type historyPageView struct {
	Total      int64              `json:"total"`
	Rows       []historyEntryView `json:"rows"`
	NextCursor *string            `json:"next_cursor"`
}

// read answers one page as user reads it.
func (h historyHarness) read(t *testing.T, router http.Handler, user auth.User, query url.Values) (historyPageView, string) {
	t.Helper()
	rec := call(t, router, user, http.MethodGet, console.AccessHistoryPath+"?"+query.Encode(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("history %s: %d %s", query.Encode(), rec.Code, rec.Body)
	}
	var page historyPageView
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the history: %v: %s", err, rec.Body)
	}
	return page, rec.Body.String()
}

// grantAt writes one history row with its time, as the writer's columns do.
func (h historyHarness) grantAt(t *testing.T, user objectids.UserID, role string, at time.Time) objectids.ObjectID {
	t.Helper()
	var id objectids.ObjectID
	if err := h.pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.admin_role_grants (user_id, role_name, role_mode, action, actor_user_id, occurred_at, source)
VALUES ($1, $2, 'administration', 'granted', $3, $4, 'console') RETURNING id`,
		user, role, h.approver, at).Scan(&id); err != nil {
		t.Fatalf("seed a grant: %v", err)
	}
	return id
}

func (h historyHarness) overrideAt(t *testing.T, writer objectids.UserID, override bool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := h.pool.QueryRow(t.Context(), `
INSERT INTO centry.audit_events
    (timestamp, user_guid, project_guid, event_type, action, http_method, http_route, status_code,
     credential_kind, central_override, reason_code, reason)
VALUES ($1, $2, $4, 'api', 'member.add', 'POST', '/api/v2/console/project_members/{mode}/{projectID}', 200,
        'token', $3, 'incident', 'OVERRIDE-REASON-TEXT') RETURNING id`, at, writer, override,
		objectids.ProjectIDFromTestNumber(77)).Scan(&id); err != nil {
		t.Fatalf("seed an audit row: %v", err)
	}
	return id
}

func kindsOf(rows []historyEntryView) []string {
	kinds := make([]string, 0, len(rows))
	for _, row := range rows {
		kinds = append(kinds, row.Kind+":"+row.Action)
	}
	return kinds
}

// Acceptance (issue 2621): an assignment, a removal and a central override
// write appear in one list in time order, each with its kind, actor and
// source. All three are written by the production writers.
func TestTheHistoryListsAnAssignmentARemovalAndACentralOverrideInTimeOrder(t *testing.T) {
	h := newHistoryHarness(t)
	router := h.router(t)
	before := time.Now().UTC().Add(-time.Second)
	origin := rolegrants.Origin{ActorUserID: h.approver, Source: rolegrants.SourceConsole}
	write := func(step func(tx pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), h.pool, step); err != nil {
			t.Fatal(err)
		}
		// Each step is later than the one before by the database clock.
		time.Sleep(5 * time.Millisecond)
	}
	write(func(tx pgx.Tx) error {
		_, err := rolegrants.Grant(t.Context(), tx, h.holder, "administration", registry.RoleLLMManager, origin)
		return err
	})
	recorder := audit.NewPostgresRecorder(h.pool, nil)
	t.Cleanup(func() { _ = recorder.Close(t.Context()) })
	actor, project := h.admin, objectids.ProjectIDFromTestNumber(77)
	recorder.Record(t.Context(), audit.Event{
		Timestamp: time.Now().UTC(), UserGUID: &actor, ProjectID: new(project), EventType: "api", Action: "member.add",
		HTTPMethod: "POST", HTTPRoute: "/api/v2/console/project_members/{mode}/{projectID}",
		CredentialKind: audit.CredentialKindSession, CentralOverride: true,
		ReasonCode: "recovery", Reason: "OVERRIDE-REASON-TEXT",
	})
	// An ordinary administration write is not a central override.
	recorder.Record(t.Context(), audit.Event{
		Timestamp: time.Now().UTC(), UserGUID: &actor, EventType: "api", Action: "ordinary.write",
		CredentialKind: audit.CredentialKindSession,
	})
	if err := recorder.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	write(func(tx pgx.Tx) error {
		_, err := rolegrants.Revoke(t.Context(), tx, h.holder, "administration", registry.RoleLLMManager,
			rolegrants.Origin{ActorUserID: h.admin, Source: rolegrants.SourceAPI})
		return err
	})

	page, raw := h.read(t, router, sessionOf(h.auditor, h.auditorRef),
		url.Values{"from": {before.Format(time.RFC3339Nano)}})
	want := []string{"role_grant:revoked", "central_override:member.add", "role_grant:granted"}
	if got := kindsOf(page.Rows); !slices.Equal(got, want) || page.Total != 3 || page.NextCursor != nil {
		t.Fatalf("history = %v total %d cursor %v, want %v", got, page.Total, page.NextCursor, want)
	}
	for i, expect := range []struct {
		actor  objectids.UserID
		source string
	}{
		{h.admin, rolegrants.SourceAPI}, {h.admin, rolegrants.SourceConsole}, {h.approver, rolegrants.SourceConsole},
	} {
		row := page.Rows[i]
		if row.ActorUserID == nil || *row.ActorUserID != expect.actor || row.ActorEmail == nil ||
			row.Source == nil || *row.Source != expect.source {
			t.Fatalf("row %d = %+v, want actor %s and source %s", i, row, expect.actor, expect.source)
		}
		if i > 0 && row.OccurredAt.After(page.Rows[i-1].OccurredAt) {
			t.Fatalf("row %d is newer than the row before it: %v", i, page.Rows)
		}
	}
	override := page.Rows[1]
	if override.ProjectID == nil || *override.ProjectID != project || override.ReasonCode == nil || *override.ReasonCode != "recovery" {
		t.Fatalf("central override = %+v, want the project and the reason code", override)
	}
	if strings.Contains(raw, "OVERRIDE-REASON-TEXT") {
		t.Fatalf("the reason text of a central override is in the history: %s", raw)
	}
}

// Acceptance (issue 2621): an elevation entry carries the reason code, and the
// reason text only for a browser session of a standing holder of
// access.breakglass.review.
func TestAnElevationEntryWithholdsTheReasonTextWithoutTheReviewPermission(t *testing.T) {
	h := newHistoryHarness(t)
	elevation := h.ended(t, registry.ElevationPathApproved)
	// A role whose only administration permission is access.roles.view.
	if _, err := h.pool.Exec(t.Context(), `
WITH role AS (
    INSERT INTO public.auth_core__role (name, mode) VALUES ('history_reader', 'administration') RETURNING id
)
INSERT INTO public.auth_core__role_permission (role_id, permission) SELECT id, 'access.roles.view' FROM role`); err != nil {
		t.Fatal(err)
	}
	reader, readerRef := seedAccount(t, h.pool, "history_reader")
	router := h.router(t)
	query := url.Values{"kind": {console.HistoryKindElevation}}

	token := sessionOf(h.auditor, h.auditorRef)
	token.CredentialKind, token.BrowserSessionRef, token.TokenID = auth.CredentialKindToken, 0, "00000000-0000-0000-0000-000000000031"
	for name, test := range map[string]struct {
		caller     auth.User
		withReason bool
	}{
		"a holder of access.roles.view only":                  {sessionOf(reader, readerRef), false},
		"a token of a holder of access.breakglass.review":     {token, false},
		"a security auditor, who holds the review permission": {sessionOf(h.auditor, h.auditorRef), true},
	} {
		page, raw := h.read(t, router, test.caller, query)
		if page.Total != 1 || len(page.Rows) != 1 {
			t.Fatalf("%s: elevations = %+v", name, page)
		}
		row := page.Rows[0]
		if row.Kind != console.HistoryKindElevation || string(row.ID) != strconv.Quote(elevation.ID.String()) ||
			row.ReasonCode == nil || *row.ReasonCode != registry.ElevationReasonIncident {
			t.Fatalf("%s: entry = %+v", name, row)
		}
		if row.UserID == nil || *row.UserID != h.holder || row.Path != registry.ElevationPathApproved ||
			row.State != registry.ElevationReviewPending || row.ReviewState == nil ||
			row.StartedAt == nil || row.EndedAt == nil || !row.OccurredAt.Equal(elevation.RequestedAt) {
			t.Fatalf("%s: the lifecycle of the entry = %+v", name, row)
		}
		hasText := strings.Contains(raw, elevation.Reason)
		if hasText != test.withReason || (row.Reason != nil) != test.withReason {
			t.Fatalf("%s: reason text shown = %v, want %v: %s", name, hasText, test.withReason, raw)
		}
	}
}

// The keyset pages the union of the three sources: entries at one instant are
// served once each, in the order of the sources and then newest first, and offset
// paging answers the same list.
func TestTheHistoryPagesTheUnionByTimeAndId(t *testing.T) {
	h := newHistoryHarness(t)
	router := h.router(t)
	caller := sessionOf(h.auditor, h.auditorRef)
	base := time.Date(2027, 3, 1, 12, 0, 0, 123456000, time.UTC)
	older, newer := base.Add(-time.Hour), base.Add(time.Hour)

	var elevation uuid.UUID
	if err := h.pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.admin_elevations
    (user_id, browser_session_ref, path, reason_code, reason, requester_user_id, requested_at, duration_minutes)
VALUES ($1, $2, 'approved', 'other', 'tie', $1, $3, 60) RETURNING id`, h.holder, h.holderRef, base).Scan(&elevation); err != nil {
		t.Fatal(err)
	}
	oldest := h.grantAt(t, h.holder, "viewer_role", older)
	first := h.grantAt(t, h.holder, "tie_role", base)
	second := h.grantAt(t, h.admin, "tie_role", base)
	low := h.overrideAt(t, h.admin, true, base)
	high := h.overrideAt(t, h.holder, true, base)
	h.overrideAt(t, h.admin, false, base)
	newest := h.overrideAt(t, h.admin, true, newer)

	want := []string{
		fmt.Sprintf("central_override %d", newest),
		fmt.Sprintf("role_grant %q", second.String()),
		fmt.Sprintf("role_grant %q", first.String()),
		fmt.Sprintf("elevation %q", elevation.String()),
		fmt.Sprintf("central_override %d", high),
		fmt.Sprintf("central_override %d", low),
		fmt.Sprintf("role_grant %q", oldest.String()),
	}
	period := url.Values{
		"from": {older.Format(time.RFC3339Nano)},
		"to":   {newer.Add(time.Second).Format(time.RFC3339Nano)},
	}
	walk := func(limit int) []string {
		t.Helper()
		got, query := []string{}, url.Values{"limit": {strconv.Itoa(limit)}, "from": period["from"], "to": period["to"]}
		for range len(want) + 1 {
			page, _ := h.read(t, router, caller, query)
			if page.Total != int64(len(want)) {
				t.Fatalf("total = %d, want %d", page.Total, len(want))
			}
			for _, row := range page.Rows {
				got = append(got, row.Kind+" "+string(row.ID))
			}
			if page.NextCursor == nil {
				return got
			}
			query.Set("cursor", *page.NextCursor)
		}
		t.Fatalf("the cursor never ended: %v", got)
		return nil
	}
	for _, limit := range []int{1, 2, 3, 7, 50} {
		if got := walk(limit); !slices.Equal(got, want) {
			t.Fatalf("pages of %d = %v, want %v", limit, got, want)
		}
	}
	page, _ := h.read(t, router, caller, url.Values{"offset": {"3"}, "limit": {"2"}, "from": period["from"], "to": period["to"]})
	if len(page.Rows) != 2 || page.Rows[0].Kind+" "+string(page.Rows[0].ID) != want[3] ||
		page.Rows[1].Kind+" "+string(page.Rows[1].ID) != want[4] || page.NextCursor == nil {
		t.Fatalf("offset page = %+v", page)
	}

	// The filters: person (the subject, the person elevated, the writer),
	// kind, role and period.
	filtered := func(extra url.Values, wantRows ...string) {
		t.Helper()
		query := url.Values{"from": period["from"], "to": period["to"]}
		for key, value := range extra {
			query[key] = value
		}
		page, _ := h.read(t, router, caller, query)
		got := []string{}
		for _, row := range page.Rows {
			got = append(got, row.Kind+" "+string(row.ID))
		}
		if !slices.Equal(got, wantRows) || page.Total != int64(len(wantRows)) {
			t.Fatalf("%s = %v total %d, want %v", extra.Encode(), got, page.Total, wantRows)
		}
	}
	filtered(url.Values{"user_id": {h.holder.String()}}, want[2], want[3], want[4], want[6])
	filtered(url.Values{"kind": {console.HistoryKindCentralOverride}}, want[0], want[4], want[5])
	filtered(url.Values{"role": {"tie_role"}}, want[1], want[2])
	filtered(url.Values{"role": {"tie_role"}, "kind": {console.HistoryKindElevation}})
	// from is inside the period, to is not.
	filtered(url.Values{"from": {base.Format(time.RFC3339Nano)}, "to": {newer.Format(time.RFC3339Nano)}}, want[1:6]...)
	filtered(url.Values{"to": {base.Format(time.RFC3339Nano)}}, want[6])
}
