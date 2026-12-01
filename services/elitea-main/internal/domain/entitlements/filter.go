package entitlements

// Filter is a parsed SCIM filter, as the entitlement source reads it: the SQL
// condition and its arguments, numbered from first. scimdirectory.Filter is
// one.
//
// It is an interface, not scimdirectory.Filter itself, so that the
// entitlement repository (internal/infra/db/repos, which internal-listener
// handlers reach) does not import scimdirectory, whose group bindings write
// administration roles (ADR-0059 R4.4a). The internal listener must not reach
// that code (internal/transport TestInternalHandlersNeverResolveTheAdministrationMode).
type Filter interface {
	Condition(first int) (string, []any)
}
