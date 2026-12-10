package adminaccess_test

import (
	"os"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// The posture check and the PAT counter classify a token the same way
// (issue 2960): TokenIssuerSQL here, and the `issuer` column both validator
// queries select. sqlc cannot share a fragment, so this keeps the copies one
// text, and keeps the actor PAT's name in step with the issuer that writes
// it.
func TestTheIssuerExpressionIsOneText(t *testing.T) {
	queries, err := os.ReadFile("../db/queries/auth_pat.sql")
	if err != nil {
		t.Fatal(err)
	}
	expression := adminaccess.TokenIssuerSQL + "::text AS issuer"
	if got := strings.Count(string(queries), "    "+expression); got != 2 {
		t.Fatalf("auth_pat.sql selects the issuer expression %d times, want 2 (both validator queries)", got)
	}
	if !strings.Contains(adminaccess.TokenIssuerSQL, "'"+identityrepo.ActorPATName+"'") {
		t.Fatalf("TokenIssuerSQL does not name identityrepo.ActorPATName %q", identityrepo.ActorPATName)
	}
}
