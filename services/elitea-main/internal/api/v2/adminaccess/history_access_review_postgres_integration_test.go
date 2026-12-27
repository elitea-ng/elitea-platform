package adminaccess_test

// The access review exports in the Access history on PostgreSQL (ADR-0059
// R4.3, issue 3188): the export's own audit writer (repos.RecordAccessReview)
// and the role grant writer, read through the registered sources.

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

type accessReviewEntryView struct {
	Kind           string                              `json:"kind"`
	ID             int64                               `json:"id"`
	ActorUserID    *objectids.UserID                   `json:"actor_user_id"`
	ActorEmail     *string                             `json:"actor_email"`
	Source         *string                             `json:"source"`
	CredentialKind *string                             `json:"credential_kind"`
	ActingRoles    []string                            `json:"acting_roles"`
	Format         *string                             `json:"format"`
	Sets           []entitlements.AccessReviewSetCount `json:"sets"`
	PeriodFrom     *time.Time                          `json:"period_from"`
	PeriodTo       *time.Time                          `json:"period_to"`
}

func TestAnAccessReviewExportAndARoleAssignmentAreInOneHistory(t *testing.T) {
	h := newHistoryHarness(t)
	router := h.router(t)
	before := time.Now().UTC().Add(-time.Second)

	if err := pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) error {
		_, err := rolegrants.Grant(t.Context(), tx, h.holder, "administration", registry.RoleLLMManager,
			rolegrants.Origin{ActorUserID: h.approver, Source: rolegrants.SourceConsole})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	periodFrom := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	if err := repos.NewEntitlements(h.pool).RecordAccessReview(t.Context(), repos.AccessReviewAudit{
		UserID: h.auditor, Actor: "auditor", Format: "csv",
		Sets:   []string{entitlements.SetRoleHolders, entitlements.SetElevations},
		Counts: map[string]int{entitlements.SetRoleHolders: 3, entitlements.SetElevations: 1},
		Period: entitlements.AccessReviewPeriod{From: periodFrom},
		Route:  "/api/v2/console/entitlements/access_review", ActingRoles: []string{registry.RoleSecurityAuditor},
		CredentialKind: audit.CredentialKindSession,
	}); err != nil {
		t.Fatal(err)
	}

	page, _ := h.read(t, router, sessionOf(h.auditor, h.auditorRef), url.Values{"from": {before.Format(time.RFC3339Nano)}})
	if got, want := kindsOf(page.Rows), []string{"access_review_export:", "role_grant:granted"}; !slices.Equal(got, want) || page.Total != 2 {
		t.Fatalf("history = %v total %d, want %v", got, page.Total, want)
	}
	if page.Rows[0].OccurredAt.Before(page.Rows[1].OccurredAt) {
		t.Fatalf("the export is older than the assignment before it: %v", page.Rows)
	}

	// The export, as the wire carries it.
	rec := call(t, router, sessionOf(h.auditor, h.auditorRef), "GET",
		console.AccessHistoryPath+"?"+url.Values{"kind": {console.HistoryKindAccessReviewExport}}.Encode(), "")
	var exports struct {
		Total int64                   `json:"total"`
		Rows  []accessReviewEntryView `json:"rows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &exports); err != nil {
		t.Fatalf("decode: %v: %s", err, rec.Body)
	}
	if exports.Total != 1 || len(exports.Rows) != 1 {
		t.Fatalf("kind=access_review_export: %s", rec.Body)
	}
	export := exports.Rows[0]
	if export.Kind != console.HistoryKindAccessReviewExport || export.ActorUserID == nil || *export.ActorUserID != h.auditor ||
		export.ActorEmail == nil || export.Source == nil || *export.Source != rolegrants.SourceConsole ||
		export.CredentialKind == nil || *export.CredentialKind != audit.CredentialKindSession ||
		!slices.Equal(export.ActingRoles, []string{registry.RoleSecurityAuditor}) {
		t.Fatalf("the export's actor = %+v", export)
	}
	if export.Format == nil || *export.Format != "csv" || len(export.Sets) != 2 ||
		export.Sets[0] != (entitlements.AccessReviewSetCount{Set: entitlements.SetRoleHolders, Rows: 3}) ||
		export.Sets[1] != (entitlements.AccessReviewSetCount{Set: entitlements.SetElevations, Rows: 1}) ||
		export.PeriodFrom == nil || !export.PeriodFrom.Equal(periodFrom) || export.PeriodTo != nil {
		t.Fatalf("the export's format, sets and period = %+v", export)
	}

	// The person filter is the person who ran it; a role filter leaves it out.
	for query, want := range map[string]int64{
		url.Values{"kind": {console.HistoryKindAccessReviewExport}, "user_id": {itoa(h.auditor)}}.Encode():            1,
		url.Values{"kind": {console.HistoryKindAccessReviewExport}, "user_id": {itoa(h.holder)}}.Encode():             0,
		url.Values{"kind": {console.HistoryKindAccessReviewExport}, "role": {registry.RoleLLMManager}}.Encode():       0,
		url.Values{"kind": {console.HistoryKindAccessReviewExport}, "to": {before.Format(time.RFC3339Nano)}}.Encode(): 0,
	} {
		got, _ := h.read(t, router, sessionOf(h.auditor, h.auditorRef), mustQuery(t, query))
		if got.Total != want || int64(len(got.Rows)) != want {
			t.Errorf("%s: %d entries, want %d", query, got.Total, want)
		}
		for _, row := range got.Rows {
			if row.Kind != console.HistoryKindAccessReviewExport {
				t.Errorf("%s: a %s entry", query, row.Kind)
			}
		}
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	values, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatal(err)
	}
	return values
}
