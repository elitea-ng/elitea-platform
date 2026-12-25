package eliteacore

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// An import writes the caller into the author columns. A principal whose id is
// not a canonical GUID names no account, so the import is refused and no row is
// given to somebody else (#504).
func TestImportPrincipalUserIDRefusesAnIDThatIsNoGUID(t *testing.T) {
	t.Parallel()

	person := objectids.UserIDFromTestNumber(42)
	for _, testCase := range []struct {
		name   string
		userID string
		wantOK bool
	}{
		{name: "a GUID", userID: person.String(), wantOK: true},
		{name: "an old number", userID: "00000000-0000-0000-0000-000000000042"},
		{name: "the empty GUID", userID: objectids.UserID{}.String()},
		{name: "upper case", userID: "0193A1C4-7A5E-7CC1-9A51-2F0E8C1D4B6A"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			ctx := auth.ContextWithUser(context.Background(), auth.User{ID: testCase.userID, UserID: testCase.userID})
			id, ok := importPrincipalUserID(ctx)
			if ok != testCase.wantOK || (ok && id.ID() != person) {
				t.Fatalf("importPrincipalUserID with user id %q = (%s, %t), want ok %t",
					testCase.userID, id.ID(), ok, testCase.wantOK)
			}
		})
	}
}
