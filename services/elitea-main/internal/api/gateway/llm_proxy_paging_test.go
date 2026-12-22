package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// pagingQuerier remembers the arguments of every statement and then fails
// it, so a test can read what the handler asked the database without a
// database. The handlers answer a failed read with an explained empty page,
// which is why the request still completes.
type pagingQuerier struct {
	calls []pagedCall
}

type pagedCall struct {
	sql  string
	args []any
}

func (q *pagingQuerier) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.calls = append(q.calls, pagedCall{sql, args})
	return nil, errors.New("recorded")
}

func (q *pagingQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	panic("not used by these tests")
}

func (q *pagingQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	panic("not used by these tests")
}

func TestParsePageDefaultsClampsAndNeverRefuses(t *testing.T) {
	cases := []struct {
		query    string
		limit    int
		offset   int
		supplied bool
	}{
		{"", 50, 0, false},
		{"limit=10&offset=20", 10, 20, true},
		{"limit=100000", 200, 0, true}, // above the maximum: clamped
		{"limit=0&offset=-3", 50, 0, true},
		{"limit=abc&offset=x", 50, 0, true},
	}
	for _, c := range cases {
		values, _ := url.ParseQuery(c.query)
		got := parsePage(values, "limit", "offset", 50, 200)
		if got.limit != c.limit || got.offset != c.offset || got.supplied != c.supplied {
			t.Errorf("%q: got %+v, want limit %d offset %d supplied %v", c.query, got, c.limit, c.offset, c.supplied)
		}
	}
}

// A request that paged is never told it was truncated; one that did not is
// told when rows were left out.
func TestTruncatedIsFalseWhenPagedAndHonestWhenNot(t *testing.T) {
	if (pageRequest{supplied: true}).truncated(50, 1800) {
		t.Error("a paged response must not report truncated")
	}
	if !(pageRequest{}).truncated(50, 1800) {
		t.Error("an unpaged response that left rows out must say so")
	}
	if (pageRequest{}).truncated(50, 50) {
		t.Error("an unpaged response that holds everything is not truncated")
	}
}

func TestListModelsPassesPagingAndFiltersToTheStatement(t *testing.T) {
	q := &pagingQuerier{}
	handler := NewLLMProxyHandler(q, nil)
	target := "/models?window=7d&q=GPT&provider=openai&used_only=true&overridden_only=true&unpriced_only=true&limit=999&offset=40"
	recorder := httptest.NewRecorder()
	handler.ListModels(recorder, httptest.NewRequest(http.MethodGet, target, nil))

	if len(q.calls) == 0 {
		t.Fatal("the handler never queried")
	}
	call := q.calls[0]
	if call.sql != listModelsSQL {
		t.Fatal("the first statement is not the catalogue page")
	}
	want := []any{"604800 seconds", "%gpt%", "openai", true, true, true, 200, 40}
	if len(call.args) != len(want) {
		t.Fatalf("args = %v, want %v", call.args, want)
	}
	for i := range want {
		if call.args[i] != want[i] {
			t.Errorf("arg $%d = %v, want %v", i+1, call.args[i], want[i])
		}
	}
}

func TestListModelsDefaultsToFiftyRows(t *testing.T) {
	q := &pagingQuerier{}
	NewLLMProxyHandler(q, nil).ListModels(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/models", nil))
	args := q.calls[0].args
	if args[6] != 50 || args[7] != 0 || args[3] != false || args[4] != false || args[5] != false {
		t.Fatalf("args = %v", args)
	}
}

// The order is total: a tie on (provider, model_name) cannot reorder between
// pages, and the page is cut after the order, not before it.
func TestCatalogueOrderIsTotalAndPageIsCutAfterIt(t *testing.T) {
	order := strings.Index(listModelsSQL, "ORDER BY m.provider, m.model_name, m.id")
	limit := strings.Index(listModelsSQL, "LIMIT $7 OFFSET $8")
	if order < 0 || limit < order {
		t.Fatal("the catalogue page does not order by (provider, model_name, id) before LIMIT/OFFSET")
	}
	if !strings.Contains(listModelsSQL, "count(*) OVER ()") {
		t.Error("the page does not carry the filtered total")
	}
}

func TestUsageSectionsPageIndependentlyAndOrderIsTotal(t *testing.T) {
	for name, sql := range map[string]string{"models": usageModelsSQL, "projects": usageProjectsSQL, "members": usageMembersSQL} {
		if !strings.Contains(sql, "LIMIT $2 OFFSET $3") {
			t.Errorf("%s: no offset", name)
		}
	}
	if !strings.Contains(usageProjectsSQL, "ORDER BY 7 DESC, e.project_id") {
		t.Error("projects: no unique tie-break")
	}
	if !strings.Contains(usageMembersSQL, "ORDER BY 7 DESC, e.user_id") {
		t.Error("members: no unique tie-break")
	}
	if !strings.Contains(usageModelsSQL, "provider, model, operation, unit NULLS FIRST") {
		t.Error("models: no unique tie-break")
	}
}
