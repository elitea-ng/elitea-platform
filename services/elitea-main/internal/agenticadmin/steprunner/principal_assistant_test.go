package steprunner

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// A run principal that names its execution grant (the admin assistant's turn)
// keeps the grant through the person and back: the resolver and the admission
// function decide on it.
func TestARunPersonCarriesItsGrantThroughThePrincipal(t *testing.T) {
	person := Person{
		UserID: objectids.UserIDFromTestNumber(5), Email: "p@example.test", Kind: auth.CredentialKindRun,
		TokenID: "grant-1", AssistantGrant: "grant-1", Scopes: []string{"admin:personal_data"},
	}
	user, err := person.User()
	if err != nil {
		t.Fatal(err)
	}
	if user.CredentialKind != auth.CredentialKindRun || user.AssistantGrantID != "grant-1" || user.TokenID != "grant-1" ||
		len(user.CredentialScopes) != 1 || user.CredentialScopes[0] != "admin:personal_data" {
		t.Fatalf("the principal is %+v", user)
	}
	back, err := PersonOf(user)
	if err != nil || back.AssistantGrant != "grant-1" {
		t.Fatalf("the person is %+v, %v", back, err)
	}
	// A run credential with no grant stays what it was: no administration set.
	plain := person
	plain.AssistantGrant = ""
	plain.Scopes = []string{"admin:personal_data"}
	user, err = plain.User()
	if err != nil || user.AssistantGrantID != "" || len(user.CredentialScopes) != 0 {
		t.Fatalf("a run with no grant: %+v, %v", user, err)
	}
	if got := user.Credential(); got.AssistantGrantID != "" {
		t.Fatalf("the credential of a run with no grant names %q", got.AssistantGrantID)
	}
}
