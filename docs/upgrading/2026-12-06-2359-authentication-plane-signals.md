# Security signals: refusals of the other authentication planes (#2359, ADR-0058)

**What changes.**

- Five client-facing planes that check a credential of their own now raise
  `access.authn_failed` for each refused credential, with the label `plane`
  and a closed `reason`: inbound pipeline and agent triggers
  (`pipeline_trigger`), the SCIM bearer token and token endpoint
  (`scim_bearer`, `scim_token`), the shared-link password (`shared_link`),
  the governed MCP endpoint's OAuth token (`mcp`) and the desktop and mobile
  sign-in (`native`).
- Each failure-limiter refusal of those planes raises
  `access.authn_throttled` with its `stage`: `scim_token`,
  `shared_link_unlock`, `native_token`, `native_authorize`, `native_revoke`.
- A request that presents no credential raises nothing. No answer, status,
  header, timing or audit row changes. No signal holds a secret, token,
  password, client id, code or link token.
- A trigger refusal belongs to the trigger's project once the trigger is
  found, a shared-link refusal to the link's project once the link is
  found; every other refusal is in the platform partition.

**Who is affected.** Installs that record security signals and export them
to a SIEM: `access.authn_failed` and `access.authn_throttled` now have new
`plane`, `reason` and `stage` values. These labels need no taxonomy version
of their own; the same release raises the taxonomy to 1.10.0 for the
identity and access rules (see the #2367 note), so a receiver that validates
`signal.taxonomy_version` should accept 1.10.0.

**What to do.** Nothing is required. A SIEM rule or dashboard that lists
`plane` values should accept the new ones. The full reason table is on the
docs page Audit evidence and retention, "The other client-facing
authentication planes".
