package adminaccess

// Planning a console only step (ADR-0064 decision 3, plan_sso_setup; story
// M3.4, issue 3838).
//
// An entry marked console only is never applied by an agent, and no plan that
// holds one is applied from a client: the plan store answers the console link.
// Planning it is another matter. A plan changes nothing, shows the step with its
// mark, and lets the person do it on the plan page of the console. The identity
// setup is the tool that plans such steps, so the plan gate lets the entries of
// the identity setup through (ConsoleOnlyPlannable), and no other console only
// entry.
//
// The identity trust permission is seeded only: no scope of a client opens it.
// The ADR plans these steps under the permissions of the area a client can hold,
// identity.sso.view and identity.sso.settings.manage, so a step on a trust entry
// is planned under the settings permission (PlanPermission). Applying it, in the
// console, asks for the entry's own permission, as the route does.

// ConsoleOnlyPlannable reports whether a plan may hold the entry: it is marked
// console only and is an entry of the identity setup.
func ConsoleOnlyPlannable(entry Action) bool {
	return entry.ConsoleOnly && (entry.Permission == IdentitySSOTrustManage || entry.Permission == IdentitySSOSettingsManage)
}

// PlanPermission is the permission a step on entry is planned under: the
// settings permission for a trust entry, whose own permission no client scope
// opens, and the entry's own for any other.
func PlanPermission(entry Action) string {
	if ConsoleOnlyPlannable(entry) && entry.Permission == IdentitySSOTrustManage {
		return IdentitySSOSettingsManage
	}
	return entry.Permission
}

// PlannedAs is the entries as the scope and the permission gates see them while
// a step is only being planned.
func PlannedAs(entries []Action) []Action {
	planned := make([]Action, len(entries))
	for i, entry := range entries {
		planned[i] = entry
		planned[i].Permission = PlanPermission(entry)
	}
	return planned
}
