package adminmcp

import (
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The composed admission is what opens a resource of the table. It admits the
// administration endpoint, so the project MCP server and the model endpoint
// are refused as switched off, before it reads anything (the querier is nil).
func TestTheAdmissionOpensNoResourceButTheAdministrationEndpoint(t *testing.T) {
	resources := nativeauth.NewResources("https://elitea.example.test")
	for _, uri := range []string{
		"https://elitea.example.test/app/00000000-0000-0000-0000-000000000007/mcp", "https://elitea.example.test/app/00000000-0000-0000-0000-000000000001/mcp", "https://elitea.example.test/llm",
	} {
		resource, ok := resources.Lookup(uri)
		if !ok {
			t.Fatalf("%s is no resource", uri)
		}
		err := AdmitResource(t.Context(), nil, resource, nativeauth.ResourcePerson{UserID: objectids.UserIDFromTestNumber(1), Email: "a@example.test"})
		if !errors.Is(err, nativeauth.ErrResourceDisabled) {
			t.Errorf("AdmitResource(%s) = %v, want ErrResourceDisabled", uri, err)
		}
		if _, err := (Consent{}).Offer(t.Context(), resource, auth.User{}); !errors.Is(err, nativeauth.ErrInvalidTarget) {
			t.Errorf("Offer(%s) = %v, want ErrInvalidTarget", uri, err)
		}
	}
}
