package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type recordingRoot struct {
	requests []*http.Request
	write    func(http.ResponseWriter)
}

func (r *recordingRoot) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.requests = append(r.requests, req)
	if r.write != nil {
		r.write(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{}`))
}

// A route that the catalogue does not list is not reachable, whoever asks:
// nothing is sent to the router.
func TestTheGetterRefusesARouteThatIsNotInTheCatalogue(t *testing.T) {
	catalogue, err := reads.Load()
	if err != nil {
		t.Fatal(err)
	}
	root := &recordingRoot{}
	getter := routerGetter{root: root, catalogue: catalogue}
	for _, route := range []string{
		"/api/v2/console/gateway/logs", "/api/v2/console/security_signals/stream", "/api/v2/console/access/sealed_credentials",
		"/api/v2/console/users/console/1", "/api/v2/console/access/roles/../tokens", "", "/mcp/console",
	} {
		if _, err := getter.Get(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001"}, route, nil, nil); !errors.Is(err, errRouteNotInCatalogue) {
			t.Errorf("%q: err = %v", route, err)
		}
	}
	if len(root.requests) != 0 {
		t.Fatalf("%d requests reached the router", len(root.requests))
	}
}

func TestTheGetterMakesAGetAsTheInProcessPerson(t *testing.T) {
	catalogue, _ := reads.Load()
	root := &recordingRoot{}
	getter := routerGetter{root: root, catalogue: catalogue}
	user := auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", CredentialKind: auth.CredentialKindMCP}
	reply, err := getter.Get(context.Background(), user, "/api/v2/console/access/roles/{user_id}/suggestion",
		map[string]string{"user_id": "00000000-0000-0000-0000-000000000012"}, url.Values{"x": {"a b&c=d"}})
	if err != nil || reply.Status != http.StatusOK || string(reply.Body) != `{}` {
		t.Fatalf("reply = %+v, err = %v", reply, err)
	}
	request := root.requests[0]
	if request.Method != http.MethodGet || request.URL.Path != "/api/v2/console/access/roles/00000000-0000-0000-0000-000000000012/suggestion" ||
		request.URL.Query().Get("x") != "a b&c=d" || request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" {
		t.Fatalf("request = %+v", request)
	}
	person, ok := auth.InProcessPrincipal(request.Context())
	if !ok || person.ID != "00000000-0000-0000-0000-000000000007" || person.CredentialKind != auth.CredentialKindMCP {
		t.Fatalf("principal = %+v, %v", person, ok)
	}
	// A value that would climb out of its segment stays one segment.
	if _, err := getter.Get(context.Background(), user, "/api/v2/console/access/roles/{user_id}/suggestion",
		map[string]string{"user_id": "../../tokens"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := root.requests[1].URL.EscapedPath(); strings.Contains(got, "/tokens") && !strings.Contains(got, "%2F") {
		t.Fatalf("the path climbed: %s", got)
	}
	// A route with a parameter nobody bound is refused.
	if _, err := getter.Get(context.Background(), user, "/api/v2/console/access/roles/{user_id}/suggestion", nil, nil); !errors.Is(err, errRouteNotInCatalogue) {
		t.Fatalf("err = %v", err)
	}
}

func TestTheGetterBoundsTheAnswer(t *testing.T) {
	catalogue, _ := reads.Load()
	root := &recordingRoot{write: func(w http.ResponseWriter) {
		chunk := []byte(strings.Repeat("x", 1<<20))
		for range 6 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}}
	_, err := routerGetter{root: root, catalogue: catalogue}.Get(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000001"},
		"/api/v2/console/access/posture", nil, nil)
	if !errors.Is(err, errReadTooLarge) {
		t.Fatalf("err = %v", err)
	}
}
