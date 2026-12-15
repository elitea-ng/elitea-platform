package rules

// The rule derived.admin_membership_spread of ADR-0059 R1.11 (issue #2578;
// ADR-0059 decision 3, "A second account is detected, not prevented", and
// decision 8; ADR-0058 decision 5). Nothing prevents a project
// administrator from adding a second account to a project: owner decision 8
// relies on detection. One membership is not suspicious; many by one actor
// are.
//
// It counts access.admin_membership_granted, which R1.6 (#2510) raises only
// for a membership written by an actor who is not a member of the project,
// so a project the actor is a member of never counts. It counts distinct
// projects, in two groups:
//
//   - per actor and receiving account (the target {user, <surrogate>}):
//     the projects one actor gave one account;
//   - per actor: the projects one actor wrote memberships into.
//
// Both fire on the actor (Fire), so an actor raises at most one derived
// signal per window, and grants by two actors are never added together. The
// per-account count is never above the per-actor count; it is listed first
// so that, when one account received the memberships, the derived signal
// names that account (by its surrogate) as its target.
//
// The defaults are the issue's: more than 5 projects in 24 hours (threshold
// 6), minimum confidence medium. The membership signal has no detector and
// comes from the server, so it counts as high. The rule can be tuned
// (Overrides) and is never removed.

import (
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the rule.
const (
	MembershipSpreadThreshold = 6
	MembershipSpreadWindow    = 24 * time.Hour
)

// MembershipSpread is the rule as registered on Default.
func MembershipSpread() Rule {
	return Rule{
		ID:            securitysignal.TypeAdminMembershipSpread,
		GroupBy:       GroupByActor,
		Title:         "One actor writes central memberships into many projects, or gives one account many",
		Types:         []string{securitysignal.TypeAdminMembershipGranted},
		Groups:        membershipSpreadGroups,
		Member:        MemberProject,
		Threshold:     MembershipSpreadThreshold,
		Window:        MembershipSpreadWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

// membershipSpreadGroups is the per-account group (when the signal names
// its account) and the per-actor group, both firing on the actor.
func membershipSpreadGroups(e securitysignal.Entry) []Group {
	actor, ok := BySubject(e)
	if !ok {
		return nil
	}
	var out []Group
	if t := e.Target; t != nil && person(t.Type) {
		if account, ok := ByTarget(e); ok {
			if both, ok := Compose(actor, account); ok {
				out = append(out, Group{Key: both, Fire: actor})
			}
		}
	}
	return append(out, Group{Key: actor})
}

func init() {
	if err := Register(MembershipSpread()); err != nil {
		panic(err)
	}
}
