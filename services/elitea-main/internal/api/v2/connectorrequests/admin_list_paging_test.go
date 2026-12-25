package connectorrequests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// pagingStore answers a list of `held` requests, newest first, through the same
// limit and offset the repository applies, and counts the filtered set.
type pagingStore struct {
	Store
	held   int
	filter repos.ConnectorRequestFilter
}

func (s *pagingStore) List(_ context.Context, filter repos.ConnectorRequestFilter) ([]connectorapproval.Request, error) {
	s.filter = filter
	var out []connectorapproval.Request
	for id := s.held - filter.Offset; id >= 1 && len(out) < filter.Limit; id-- {
		out = append(out, connectorapproval.Request{ID: objectids.V4FromTestNumber[objectids.ObjectID](uint64(id))})
	}
	return out, nil
}

func (s *pagingStore) Count(context.Context, repos.ConnectorRequestFilter) (int, error) {
	return s.held, nil
}

func (s *pagingStore) UserNames(context.Context, []objectids.UserID) (map[objectids.UserID]repos.ConnectorRequestUser, error) {
	return nil, nil
}

func adminList(t *testing.T, store *pagingStore, query string) (rows int, body map[string]any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewHandler(store, nil).AdminList(recorder, httptest.NewRequest(http.MethodGet, "/connector_requests"+query, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	list, _ := body["rows"].([]any)
	return len(list), body
}

// A caller that names no limit still gets the newest 200, as before paging,
// and now also the real total.
func TestAdminListWithoutALimitKeepsTheEarlierPageAndReportsTheTotal(t *testing.T) {
	rows, body := adminList(t, &pagingStore{held: 450}, "")
	if rows != 200 || body["total"] != float64(450) {
		t.Fatalf("rows = %d, total = %v; want 200 of 450", rows, body["total"])
	}
}

func TestAdminListPagesByLimitAndOffsetAndTotalIsTheFilteredCount(t *testing.T) {
	store := &pagingStore{held: 130}
	rows, body := adminList(t, store, "?limit=50&offset=100")
	if rows != 30 || body["total"] != float64(130) || body["offset"] != float64(100) || body["limit"] != float64(50) {
		t.Fatalf("rows = %d, body = %v", rows, body)
	}
	if store.filter.Offset != 100 || store.filter.Limit != 50 {
		t.Fatalf("the store was asked for %+v", store.filter)
	}
}

func TestAdminListClampsALimitAboveTheMaximum(t *testing.T) {
	store := &pagingStore{held: 900}
	rows, _ := adminList(t, store, "?limit=100000&offset=-5")
	if rows != adminListMax || store.filter.Limit != adminListMax || store.filter.Offset != 0 {
		t.Fatalf("rows = %d, filter = %+v", rows, store.filter)
	}
}
