package applications

import (
	"context"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/go-chi/chi/v5"
)

type applicationListRecorder struct {
	domain.Repository
	request domain.ListRequest
	calls   int
}

func (r *applicationListRecorder) List(_ context.Context, request domain.ListRequest) (domain.ListResponse, error) {
	r.request = request
	r.calls++
	return domain.ListResponse{Rows: []domain.Application{}, Total: 0}, nil
}

func TestApplicationListHTTPForwardsValidatedFiltersAndExactOffset(t *testing.T) {
	repo := &applicationListRecorder{}
	router := chi.NewRouter()
	router.Get("/apps/{projectID}", NewHandler(repo).List)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/apps/7?ids="+objectids.ApplicationIDFromTestNumber(3).String()+","+objectids.ApplicationIDFromTestNumber(4).String()+"&tags=red,blue&statuses=draft,published&author_id=00000000-0000-0000-0000-000000000009&my_liked=true&without_tags=false&agents_type=all&limit=3&offset=4&sort_by=name&sort_order=asc&trend_start_period=2026-01-01T00:00:00&trend_end_period=2026-02-01T00:00:00", nil))
	req := repo.request
	if response.Code != 200 || repo.calls != 1 || req.ProjectID != "7" || req.Offset == nil || *req.Offset != 4 || req.Page != 2 || req.PageSize != 3 || !req.MyLiked || req.AuthorID != objectids.UserIDFromTestNumber(9) || req.SortBy != "name" || req.SortOrder != "asc" || req.TrendStart == nil || req.TrendEnd == nil || !reflect.DeepEqual(req.IDs, []objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(4)}) || !reflect.DeepEqual(req.Statuses, []string{"draft", "published"}) || req.Tags != "red,blue" {
		t.Fatalf("status=%d request=%+v", response.Code, req)
	}
}

func TestApplicationListRejectsUnboundedOrInvalidFilters(t *testing.T) {
	for _, query := range []string{"ids=" + strings.Repeat("1,", 100) + "2", "limit=101", "offset=100001", "offset=-1", "author_id=2147483648", "statuses=,draft", "my_liked=maybe", "agents_type=wrong", "sort_by=name;DROP", "sort_order=DESC;DROP", "trend_end_period=2026-01-01T00:00:00", "trend_start_period=bad", "trend_start_period=2026-02-01T00:00:00&trend_end_period=2026-01-01T00:00:00", "query=" + strings.Repeat("x", 1025), "folder_id=abc", "folder_id=1;DROP", "folder_id=-4", "folder_id=1234567890"} {
		t.Run(query[:min(len(query), 40)], func(t *testing.T) {
			repo := &applicationListRecorder{}
			router := chi.NewRouter()
			router.Get("/apps/{projectID}", NewHandler(repo).List)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest("GET", "/apps/7?"+query, nil))
			if response.Code != 400 || repo.calls != 0 {
				t.Fatalf("status=%d calls=%d", response.Code, repo.calls)
			}
		})
	}
}

func TestApplicationListAcceptsArrayTagAndStatusQueryParameters(t *testing.T) {
	req, err := parseApplicationList(url.Values{"tags[]": {"red", "blue"}, "statuses[]": {"published", "draft"}})
	if err != nil || req.Tags != "red,blue" || len(req.Statuses) != 2 {
		t.Fatalf("request=%+v err=%v", req, err)
	}
}

func TestApplicationListForwardsAProjectFolderID(t *testing.T) {
	repo := &applicationListRecorder{}
	router := chi.NewRouter()
	router.Get("/apps/{projectID}", NewHandler(repo).List)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/apps/7?folder_id=4&agents_type=classic", nil))
	if response.Code != 200 || repo.calls != 1 || repo.request.FolderID != "4" {
		t.Fatalf("status=%d calls=%d folder=%q", response.Code, repo.calls, repo.request.FolderID)
	}
}

// Issue 3542: the pipeline pickers ask for the nesting fields with
// include_nesting_tiers=true; only that value turns them on.
func TestApplicationListHTTPForwardsIncludeNestingTiers(t *testing.T) {
	for query, want := range map[string]bool{"include_nesting_tiers=true": true, "include_nesting_tiers=false": false, "": false} {
		repo := &applicationListRecorder{}
		router := chi.NewRouter()
		router.Get("/apps/{projectID}", NewHandler(repo).List)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/apps/7?"+query, nil))
		if response.Code != 200 || repo.request.IncludeNestingTiers != want {
			t.Fatalf("%q: status=%d include=%v, want %v", query, response.Code, repo.request.IncludeNestingTiers, want)
		}
	}
}

// An id that is not an agent GUID asks for an agent nobody has: the request
// still reaches the list, carrying the nil GUID that matches nothing (never a
// 400 that tells a number from an unknown GUID).
func TestApplicationListIDsThatAreNotGUIDsMatchNothing(t *testing.T) {
	known, err := objectids.ParseApplicationID("0000000a-0000-4000-8000-00000000000b")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"0", "3.5", "7", strings.ToUpper(known.String()), "00000000-0000-0000-0000-000000000000"} {
		repo := &applicationListRecorder{}
		router := chi.NewRouter()
		router.Get("/apps/{projectID}", NewHandler(repo).List)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/apps/7?ids="+bad+","+known.String(), nil))
		want := []objectids.ApplicationID{{}, known}
		if response.Code != 200 || repo.calls != 1 || !reflect.DeepEqual(repo.request.IDs, want) {
			t.Fatalf("ids=%s: status=%d calls=%d ids=%v", bad, response.Code, repo.calls, repo.request.IDs)
		}
	}
}
