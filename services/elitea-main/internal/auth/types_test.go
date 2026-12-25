package auth_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func TestOwningUserIDDoesNotConfuseLegacyTokenIDWithUserID(t *testing.T) {
	user := objectids.UserIDFromTestNumber(42)
	token := objectids.TokenIDFromTestNumber(900)
	for _, test := range []struct {
		name string
		user auth.User
		want objectids.UserID
		ok   bool
	}{
		{
			name: "direct user",
			user: auth.User{ID: user.String(), AuthType: "user"},
			want: user,
			ok:   true,
		},
		{
			name: "resolved token owner",
			user: auth.User{ID: token.String(), TokenID: token.String(), UserID: user.String(), AuthType: "token"},
			want: user,
			ok:   true,
		},
		{
			name: "unresolved token",
			user: auth.User{ID: token.String(), TokenID: token.String(), AuthType: "token"},
			ok:   false,
		},
		{
			name: "invalid direct user",
			user: auth.User{ID: "not-an-id", AuthType: "user"},
			ok:   false,
		},
		{
			name: "a number is no user id",
			user: auth.User{ID: objectids.UserIDFromTestNumber(42).String(), AuthType: "user"},
			ok:   false,
		},
		{
			name: "an upper-case GUID is no user id",
			user: auth.User{ID: "00000000-0000-0000-0000-00000000ABCD", AuthType: "user"},
			ok:   false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := test.user.OwningUserID()
			if ok != test.ok || got != test.want {
				t.Fatalf("OwningUserID() = (%s, %v), want (%s, %v)", got, ok, test.want, test.ok)
			}
		})
	}
}
