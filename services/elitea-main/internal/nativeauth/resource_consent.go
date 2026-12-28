package nativeauth

import (
	"context"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
	// Paragraph is the sentence that says what the client asks for on this
	// resource, in words. Empty shows the page's neutral sentence.
	Paragraph string
	// Lifetime says how long the session lasts and how to end it. Empty says
	// nothing about it.
	Lifetime string
	// Nothing is shown instead of the scopes when the person can grant none.
	Nothing string
	// Projects asks the person to choose a project. Nil asks for none.
	Projects *ProjectChoice
}

// ProjectChoice is the project a person picks at consent. The posted id must
// be one of Options: the server holds the answer to them again when it is
// posted, and never trusts the page.
type ProjectChoice struct {
	// Label names what the project is for ("Bill the model calls to").
	Label string
	// Options are the projects the person belongs to, the default first.
	Options []ProjectOption
}

// ProjectOption is one project the person may pick.
type ProjectOption struct {
	ID   objectids.ProjectID
	Name string
}

// Has reports whether id is one of the options.
func (c *ProjectChoice) Has(id objectids.ProjectID) bool {
	if c == nil || !id.Valid() {
		return false
	}
	for _, option := range c.Options {
		if option.ID == id {
			return true
		}
	}
	return false
}

// Default is the project that is chosen when the page opens, the zero id for none.
func (c *ProjectChoice) Default() objectids.ProjectID {
	if c == nil || len(c.Options) == 0 {
		return objectids.ProjectID{}
	}
	return c.Options[0].ID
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
