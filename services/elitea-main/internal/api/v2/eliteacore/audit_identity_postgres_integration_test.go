package eliteacore_test

// ADR-0058 E11.1a (#2481) and E10.4a (#2476): the Audit Trail reads resolve a
// person's email from the account table at read time, and the free-text
// search matches exactly the fields the page names.
//
// The defect a "does it 200?" test passes through: the stored copy of the
// email on every row. It reads like the right answer until the person
// changes their address or is deleted, and then it shows an address that is
// no longer theirs, or the address of someone who was erased. So every case
// below makes the stored copy DIFFER from the account.

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

// identityFixture seeds, all stored with the email they had when written:
//
//	ada  — 2 spans of trace t-ada; her account's email changed since;
//	bo   — 1 span of trace t-bo; his account was then deleted (erased);
//	label — 1 span with no user id and a SCIM client's actor label, stored
//	        in actor_label as the writers do since shared 0336 (ADR-0058
//	        E11.1b); the readers fall back to user_email for older rows.
type identityFixture struct {
	adaID objectids.UserID
	boID  objectids.UserID
}

func seedIdentityFixture(t *testing.T, pool *pgxpool.Pool) identityFixture {
	t.Helper()
	ctx := context.Background()
	fixture := identityFixture{
		adaID: seedAccount(t, pool, "ada@autotest.local"),
		boID:  seedAccount(t, pool, "bo@autotest.local"),
	}
	insert := func(offset time.Duration, userID any, email, action, traceID, spanID string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, user_guid, user_email, event_type, action, duration_ms, is_error, trace_id, span_id)
VALUES ($1, $2, $3, 'api', $4, 5, false, $5, $6)`,
			baseInstant.Add(offset), userID, email, action, traceID, spanID); err != nil {
			t.Fatalf("seed audit event: %v", err)
		}
	}
	insert(0, fixture.adaID, "ada@autotest.local", "ada root", "t-ada", "a1")
	insert(time.Second, fixture.adaID, "ada@autotest.local", "ada child", "t-ada", "a2")
	insert(time.Minute, fixture.boID, "bo@autotest.local", "bo action", "t-bo", "b1")
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, actor_label, event_type, action, duration_ms, is_error, trace_id, span_id)
VALUES ($1, 'scim:directory-sync', 'api', 'label action', 5, false, 't-label', 'l1')`,
		baseInstant.Add(2*time.Minute)); err != nil {
		t.Fatalf("seed the labelled audit event: %v", err)
	}

	if _, err := pool.Exec(ctx, `UPDATE public.auth_core__user SET email = 'ada.current@autotest.local' WHERE id = $1`,
		fixture.adaID); err != nil {
		t.Fatalf("change ada's email: %v", err)
	}
	// The user deletion of the admin Users page and the erasure of a person
	// remove the account row (internal/api/v2/admin/users.go); the stored
	// copy on the audit rows stays until E11.1c.
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, fixture.boID); err != nil {
		t.Fatalf("delete bo's account: %v", err)
	}
	return fixture
}

func spansByAction(listing auditSpanListing) map[string]auditSpanRow {
	byAction := map[string]auditSpanRow{}
	for _, row := range listing.Rows {
		byAction[row.Action] = row
	}
	return byAction
}

func emailOf(value *string) string {
	if value == nil {
		return "<none>"
	}
	return *value
}

func TestAuditTrailSpansShowTheCurrentEmailAndNoneForADeletedAccount(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	fixture := seedIdentityFixture(t, pool)

	byAction := spansByAction(readSpans(t, router, "limit=50"))
	for action, want := range map[string]string{
		"ada root":     "ada.current@autotest.local",
		"ada child":    "ada.current@autotest.local",
		"bo action":    "<none>",
		"label action": "scim:directory-sync",
	} {
		row, ok := byAction[action]
		if !ok {
			t.Fatalf("span %q missing", action)
		}
		if got := emailOf(row.UserEmail); got != want {
			t.Errorf("span %q user_email = %s, want %s", action, got, want)
		}
	}
	// A deleted person keeps the id, so the page can show "deleted user" and it.
	if row := byAction["bo action"]; row.UserID == nil || *row.UserID != fixture.boID {
		t.Errorf("bo's span user_id = %v, want %s", row.UserID, fixture.boID)
	}
}

func TestAuditTrailTracesShowTheCurrentEmailAndNoneForADeletedAccount(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	fixture := seedIdentityFixture(t, pool)

	listing := readTraces(t, router, "limit=50")
	// The trace names its user, so a deleted person's trace reads "deleted
	// user" with the id rather than a dash; a label trace names no user.
	if got := traceByID(t, listing, "t-bo").UserID; got == nil || *got != fixture.boID {
		t.Errorf("trace t-bo user_id = %v, want %s", got, fixture.boID)
	}
	if got := traceByID(t, listing, "t-label").UserID; got != nil {
		t.Errorf("trace t-label user_id = %s, want none", *got)
	}
	for traceID, want := range map[string]string{
		"t-ada":   "ada.current@autotest.local",
		"t-bo":    "<none>",
		"t-label": "scim:directory-sync",
	} {
		if got := emailOf(traceByID(t, listing, traceID).UserEmail); got != want {
			t.Errorf("trace %s user_email = %s, want %s", traceID, got, want)
		}
	}
}

func TestAuditTrailSearchAndSortUseTheResolvedEmail(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	seedIdentityFixture(t, pool)

	for _, testCase := range []struct {
		search string
		want   int
	}{
		{"ada.current@", 2},
		// The stored copies match nothing: not the old address, and not the
		// address of the deleted account.
		{"ada@autotest", 0},
		{"bo@autotest", 0},
		{"scim:directory", 1},
	} {
		spans := readSpans(t, router, "limit=50&search="+url.QueryEscape(testCase.search))
		if spans.Total != testCase.want {
			t.Errorf("spans search=%s total = %d, want %d", testCase.search, spans.Total, testCase.want)
		}
		traces := readTraces(t, router, "limit=50&search="+url.QueryEscape(testCase.search))
		wantTraces := min(testCase.want, 1)
		if traces.Total != wantTraces {
			t.Errorf("traces search=%s total = %d, want %d", testCase.search, traces.Total, wantTraces)
		}
	}

	// Sorted on the resolved email: the deleted account's row (no email)
	// sorts last in both directions, and ada sorts by her CURRENT address.
	ascending := readSpans(t, router, "limit=50&sort_by=user_email&sort_order=asc")
	got := make([]string, 0, len(ascending.Rows))
	for _, row := range ascending.Rows {
		got = append(got, emailOf(row.UserEmail))
	}
	want := []string{"ada.current@autotest.local", "ada.current@autotest.local", "scim:directory-sync", "<none>"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("spans by user_email asc = %v, want %v", got, want)
	}
	traces := readTraces(t, router, "limit=50&sort_by=user_email&sort_order=desc")
	if len(traces.Rows) != 3 || traces.Rows[0].TraceID != "t-label" || traces.Rows[2].TraceID != "t-bo" {
		t.Errorf("traces by user_email desc = %+v, want t-label, t-ada, t-bo", traces.Rows)
	}
}

func TestAuditTrailReadsWithoutTheAccountTable(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	seedIdentityFixture(t, pool)
	if _, err := pool.Exec(context.Background(), `DROP TABLE public.auth_core__user CASCADE`); err != nil {
		t.Fatalf("drop the account table: %v", err)
	}

	// The reads still answer. A user's email is unknown without the table,
	// so it is absent, never the stored copy; a label row keeps its label.
	byAction := spansByAction(readSpans(t, router, "limit=50&search=action"))
	if got := emailOf(byAction["bo action"].UserEmail); got != "<none>" {
		t.Errorf("bo's span user_email = %s, want none", got)
	}
	if got := emailOf(byAction["label action"].UserEmail); got != "scim:directory-sync" {
		t.Errorf("label span user_email = %s, want the label", got)
	}
	if got := emailOf(traceByID(t, readTraces(t, router, "limit=50"), "t-ada").UserEmail); got != "<none>" {
		t.Errorf("trace t-ada user_email = %s, want none", got)
	}
	from, to := baseInstant.Add(-5*time.Minute), baseInstant.Add(5*time.Minute)
	heatmap := decodeOK[heatmapBody](t,
		auditGet(t, router, heatmapURL("audit_heatmap", from, to, "search=ada")), "GET audit_heatmap")
	if heatmap.Metadata.TotalEvents != 2 {
		t.Errorf("heatmap search=ada total_events = %d, want 2 (the actions)", heatmap.Metadata.TotalEvents)
	}
}

// TestAuditSearchMatchesTheNamedFieldsAndEscapesWildcards: the search box
// names action, entity name, route and email; the search matches those and
// nothing else, and `%`, `_` and `\` in the term match themselves.
func TestAuditSearchMatchesTheNamedFieldsAndEscapesWildcards(t *testing.T) {
	pool := newAuditPool(t)
	router := auditRouter(eliteacore.NewHandler(pool))
	ctx := context.Background()
	for _, row := range []struct{ action, entity, route, tool, model any }{
		{"update", "Quarterly report", "/api/v2/reports", nil, nil},
		{"rate 100% done", nil, nil, nil, nil},
		{"snake_case", nil, nil, nil, nil},
		{"back\\slash", nil, nil, nil, nil},
		{"plain", nil, nil, "github_search", "gpt-4o"},
		{"GET", nil, "/api/v2/console/widgets", nil, nil},
	} {
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, entity_name, http_route, tool_name, model_name, is_error)
VALUES ($1, 'api', $2, $3, $4, $5, $6, false)`,
			baseInstant, row.action, row.entity, row.route, row.tool, row.model); err != nil {
			t.Fatalf("seed audit event: %v", err)
		}
	}

	for _, testCase := range []struct {
		name, search string
		want         []string
	}{
		{"entity name", "quarterly", []string{"update"}},
		{"http route", "widgets", []string{"GET"}},
		{"action", "plain", []string{"plain"}},
		{"a literal per cent sign, not every row", "%", []string{"rate 100% done"}},
		{"a literal underscore, not any one character", "_", []string{"snake_case"}},
		{"a literal backslash", `\`, []string{`back\slash`}},
		{"not the tool name", "github", nil},
		{"not the model name", "gpt-4o", nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			listing := readSpans(t, router, "limit=50&search="+url.QueryEscape(testCase.search))
			got := make([]string, 0, len(listing.Rows))
			for _, row := range listing.Rows {
				got = append(got, row.Action)
			}
			if fmt.Sprint(got) != fmt.Sprint(testCase.want) {
				t.Fatalf("search=%q matched %v, want %v", testCase.search, got, testCase.want)
			}
			if listing.Total != len(testCase.want) {
				t.Fatalf("search=%q total = %d, want %d", testCase.search, listing.Total, len(testCase.want))
			}
		})
	}
}
