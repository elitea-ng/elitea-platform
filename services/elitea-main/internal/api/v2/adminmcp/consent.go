package adminmcp

import (
	"context"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The classes of a set of scopes (securitysignal.ScopeClass*; this package
// cannot import the ledger, and a test keeps the two equal).
const (
	ScopeClassRead         = "read"
	ScopeClassWrite        = "write"
	ScopeClassPersonalData = "personal_data"
)

var areaTitles = map[adminaccess.Area]string{
	adminaccess.AreaPeopleAccess:     "People and access",
	adminaccess.AreaProjects:         "Projects",
	adminaccess.AreaModelsSpend:      "Models and spend",
	adminaccess.AreaAgentsGovernance: "Agents and governance",
	adminaccess.AreaSecurity:         "Security",
	adminaccess.AreaPlatform:         "Platform",
}

func areaTitle(area adminaccess.Area) string {
	if title := areaTitles[area]; title != "" {
		return title
	}
	return string(area)
}

// Consent is the nativeauth.ResourceConsent of this endpoint (ADR-0064
// decision 4, "Consent"): the read and write scopes of the areas the person
// holds in their STANDING set, and the personal data scope.
type Consent struct {
	// Permissions resolves the administration set of the signed-in person.
	Permissions auth.PermissionResolver
}

// KnownScope implements nativeauth.ResourceConsent.
func (Consent) KnownScope(scope string) bool { return adminaccess.KnownAgentScope(scope) }

// Class implements nativeauth.ResourceConsent.
func (Consent) Class(scopes []string) string {
	class := ScopeClassRead
	for _, scope := range scopes {
		if scope == adminaccess.AgentScopePersonalData {
			return ScopeClassPersonalData
		}
		// Anything that is not a read scope counts as the wider class.
		if _, access, ok := adminaccess.ParseAgentScope(scope); !ok || access != adminaccess.ScopeRead {
			class = ScopeClassWrite
		}
	}
	return class
}

// Offer implements nativeauth.ResourceConsent. A resource other than this one
// is refused.
func (c Consent) Offer(ctx context.Context, resource nativeauth.Resource, person auth.User) (nativeauth.ResourceOffer, error) {
	if resource.Path != nativeauth.AdminMCPPath {
		return nativeauth.ResourceOffer{}, nativeauth.ErrInvalidTarget
	}
	resolution, err := auth.ResolveStandingAdministration(ctx, c.Permissions, person)
	if err != nil {
		return nativeauth.ResourceOffer{}, err
	}
	return offerFor(resolution.Permissions), nil
}

func offerFor(standing []string) nativeauth.ResourceOffer {
	offer := nativeauth.ResourceOffer{
		Title: "the administration of this deployment",
		Paragraph: "It asks to use the administration of this deployment in your name, " +
			"with the permissions you choose below and never more than you hold.",
		Nothing: "Your roles hold no administration area that a client can use, so there is nothing to approve.",
	}
	for _, area := range adminaccess.Areas() {
		read := adminaccess.AgentScopeName(area, adminaccess.ScopeRead)
		// Seeded-only and legacy names are members of no scope, so a person
		// who holds an area only through one is not offered it.
		members := adminaccess.AgentScopeMembers(read)
		if !slices.ContainsFunc(standing, func(name string) bool { return slices.Contains(members, name) }) {
			continue
		}
		offer.Scopes = append(offer.Scopes,
			nativeauth.ScopeOffer{Name: read, Group: areaTitle(area), Label: "Read, and prepare changes", Preselected: true},
			nativeauth.ScopeOffer{Name: adminaccess.AgentScopeName(area, adminaccess.ScopeWrite), Group: areaTitle(area),
				Label: "Apply changes"},
		)
	}
	if len(offer.Scopes) > 0 {
		offer.Scopes = append(offer.Scopes, nativeauth.ScopeOffer{
			Name: adminaccess.AgentScopePersonalData, Group: "Personal data",
			Label: "Read personal data, such as the user list and the audit trail",
		})
	}
	for _, hint := range adminaccess.AgentScopeHints(standing) {
		offer.Notes = append(offer.Notes, areaTitle(hint.Area)+" is not offered, because you hold it only through the old permission "+
			hint.Legacy+". A role with one of these permissions would offer it: "+strings.Join(hint.Narrow, ", ")+".")
	}
	return offer
}
