package adminaccess_test

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// The posture check (an administrator's aggregate, never a principal) may
// classify a token by its name: it names the actor PAT exactly as the issuer
// that writes it. The credential validator may not read the name at all
// (internal/api TestPrincipalNameIsNotDerivedFromTokenName).
func TestThePostureIssuerExpressionNamesTheActorPAT(t *testing.T) {
	if !strings.Contains(adminaccess.TokenIssuerSQL, "'"+identityrepo.ActorPATName+"'") {
		t.Fatalf("TokenIssuerSQL does not name identityrepo.ActorPATName %q", identityrepo.ActorPATName)
	}
}
