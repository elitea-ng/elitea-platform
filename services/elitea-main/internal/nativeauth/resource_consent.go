package nativeauth

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ScopeOffer is one scope the consent page shows.
type ScopeOffer struct {
	Name string
	// Group is the heading the scope is listed under.
	Group string
	Label string
	// Preselected is the state of its box when the page opens.
	Preselected bool
}

// ResourceOffer is what one person can grant for one resource.
type ResourceOffer struct {
	// Title names the resource in the sentence "<client> wants to use <title>".
	Title  string
	Scopes []ScopeOffer
	// Notes explain what is not offered and why.
	Notes []string
}

// Holds reports whether the offer has the scope.
func (o ResourceOffer) Holds(scope string) bool {
	for _, offered := range o.Scopes {
		if offered.Name == scope {
			return true
		}
	}
	return false
}

// ResourceConsent says what a person can grant for a resource. Like
// ResourceAdmission it belongs to the server of the resource, so the sign-in
// code and its page name no endpoint and no scope.
type ResourceConsent interface {
	// KnownScope reports whether the scope belongs to a protected resource.
	// An `app` client that asks for one is refused.
	KnownScope(scope string) bool
	// Offer lists what the signed-in person can grant now. It is asked when
	// the page is shown and again when it is answered.
	Offer(ctx context.Context, resource Resource, person auth.User) (ResourceOffer, error)
	// Class is the widest class of the scopes, for the security signal.
	Class(scopes []string) string
}
