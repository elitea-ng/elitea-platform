package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// An elevated write needs a transaction for its announcement (ADR-0059
// R2.8b, issue 3087). A querier that opens none refuses the write and
// writes nothing: the closed failure. The DB integration tests of
// internal/adminaccess prove the announced path.
func TestAnElevatedGovernanceWriteWithNoTransactionIsRefused(t *testing.T) {
	q := &fakeQuerier{}
	body := `{"type":"rate_limit","name":"r","data":{}}`
	request := httptest.NewRequest(http.MethodPost, "/governance", strings.NewReader(body))
	ctx := adminaccess.ContextWithElevationCaller(securityaudit.ContextWithTransactionHooks(request.Context()),
		adminaccess.ElevationCaller{Elevated: true})
	w := httptest.NewRecorder()
	NewGovernanceHandler(q).Routes(openGovernanceGates).ServeHTTP(w, request.WithContext(ctx))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("an elevated write with no transaction: %d %s, want 500", w.Code, w.Body)
	}
	if strings.Contains(q.lastSQL, "INSERT") {
		t.Fatal("the write was made with no transaction for its announcement")
	}
	// Without an elevation the same write is made as before.
	q = &fakeQuerier{rowResult: okRow("id1", "rate_limit", "r", map[string]any{}, false)}
	if got := doJSONWith(NewGovernanceHandler(q), openGovernanceGates, http.MethodPost, "/governance", body).Code; got != http.StatusOK ||
		!strings.Contains(q.lastSQL, "INSERT") {
		t.Fatalf("an unelevated write: %d, last statement %q", got, q.lastSQL)
	}
}
