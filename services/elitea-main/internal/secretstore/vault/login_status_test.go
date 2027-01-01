package vault

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore"
)

// A login that the backend throttles or times out is the backend's state, not a
// refusal of the role; any other 4xx answer is still a denial.
func TestALoginThatIsThrottledOrTimedOutIsUnavailableAndNotDenied(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusRequestTimeout:     secretstore.ErrUnavailable,
		http.StatusTooManyRequests:    secretstore.ErrUnavailable,
		http.StatusServiceUnavailable: secretstore.ErrUnavailable,
		http.StatusForbidden:          secretstore.ErrDenied,
		http.StatusBadRequest:         secretstore.ErrDenied,
		http.StatusUnauthorized:       secretstore.ErrDenied,
	} {
		h := newHarness(t)
		code := status
		h.fake.override = func(w http.ResponseWriter, r *http.Request) bool {
			if !strings.HasPrefix(r.URL.Path, "/v1/auth/") {
				return false
			}
			w.WriteHeader(code)
			return true
		}
		_, err := h.store.Read(context.Background(), sc(), ref("a/b"), 1)
		if !errors.Is(err, want) {
			t.Fatalf("login answered %d: %v, want %v", status, err, want)
		}
	}
}
