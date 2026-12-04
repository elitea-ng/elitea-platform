package securityaudit

// NewIntegrationPool gives the external test package (signal hook tests,
// ADR-0058 E2.7) an isolated database from this package's template.
var NewIntegrationPool = newOutboxPool
