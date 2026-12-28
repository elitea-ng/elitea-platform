package toolkits

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// SignedInCaller makes user 7 the caller of a request that has no caller: a
// toolkit is created by a person. A caller that the test set itself stays.
func SignedInCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, found := auth.UserFromContext(r.Context()); !found {
			id := objectids.UserIDFromTestNumber(7).String()
			r = r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: id, UserID: id}))
		}
		next.ServeHTTP(w, r)
	})
}
