# Main: the Coding clients settings, kill switches and device list fields (#4275, #4274, ADR-0064)

**What changed.** The project MCP server and the model endpoint that MCP clients
sign in to are now switched in the Configuration section **Coding clients**, each
one separately. Everything is off on a new install. Only a global administrator
can read or change the section, and no administration tool can. The section also
holds the issuer of the project MCP server (`native` or `governed_inbound`), the
consent window (15 minutes to 24 hours), the time without use and the longest
session of each endpoint (1 to 90 days, the time without use never longer than the
session), and a switch for dynamic client registration that is stored and has no
effect yet. A change applies on every replica at the next request; no restart.

**Turning an endpoint off** ends its sign-ins at once (reason `setting_off`) and
refuses the next call of an already issued token with
`403 native_auth.resource_disabled`. The administration endpoint, the other
endpoint and the sign-ins of applications are not touched. Turning the endpoint
on again does not bring the ended sign-ins back. A change that widens access (an
endpoint or registration turned on, the issuer changed, a lifetime or the consent
window raised) asks for a reason and is recorded as a security signal; one that
only narrows asks for none.

**The start-up settings.** `ELITEA_CODING_CLIENTS_ENABLED` now has three readings.
Empty leaves the decision to the section (off). `true` makes both switches read as
on until a value is saved in the section, so a deployment that already set it keeps
working. `false` keeps both endpoints closed whatever is saved, and the section says
so. A value that is not a boolean still stops elitea-main at start.
`ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER` and `ELITEA_CODING_CLIENTS_CONSENT_MAX_AGE`
are now the defaults of the issuer and of the consent window; a saved value wins.

**Device lists.** A row of the list of your devices and of the administrator's
list now has `resource` (the endpoint a sign-in is for), `default_project_id` and
`default_project_name`. All three are `null` for the sign-in of an application, and
the last two are `null` for any endpoint but the model endpoint. The name of the
project is given only to a person who belongs to that project; others get the id.
The client contract is 1.148 (additive).

**Needs your attention.**

- **No migration.** The settings are rows of the existing `centry.platform_config`.
- New error codes in the error guide: `native_auth.resource_not_allowed`, and three
  codes of the registration endpoint (`registration_disabled`,
  `registration_rate_limited`, `registration_invalid`) that nothing raises yet.
- Before this change an endpoint opened with `ELITEA_CODING_CLIENTS_ENABLED=true`
  stayed open for good; now saving the section can close it, and the flag only gives
  the starting value.
