# Security signals: five types of agentic administration (#3807, ADR-0064)

**What changes.** Security signal taxonomy 1.22.0 registers the types of
agentic administration, ahead of the endpoint that raises them (ADR-0064,
ADR-0058 Amendment 2):

| Type | Severity | Notes |
| --- | --- | --- |
| `access.agent_admin_client_authorized` | `medium` (scope class `read`), `high` (`write` or personal data) | never coalesces |
| `access.agent_admin_refused` | `info` | coalesces like any refusal |
| `access.agent_admin_critical_applied` | `high` | never coalesces; a floor type |
| `access.agent_admin_confirmation_declined` | `info` | coalesces |
| `derived.agent_admin_refusal_burst` | `medium` | rule over `access.agent_admin_refused`: 10 within 5 minutes per person and client, tunable on the Rules tab |

`platform.control_disabled` gains the change kind `agentic_admin_widened`
(an access-widening change of agentic administration). Nothing raises it yet.

**OCSF.** In the OCSF webhook format, `access.agent_admin_client_authorized`
is an Authorize Session event (class 3003, new in the export), the three
other `access.agent_admin_*` types are API Activity (6003), and the derived
rule is a Detection Finding (2004). A signal that cannot fill its class's
required attributes is exported as a Detection Finding, as for every type.

**Who is affected.** Nothing raises the new types in this release, so no
signal changes. A receiver that validates `signal.type` against a closed list
or maps OCSF classes by a fixed table needs the new names and the 3003 class
before the release that raises them; a receiver that accepts a type it does
not know needs nothing. `libs/jsonschema/audit/v1/signal-taxonomy.json` lists
the types.

**What to do.** Nothing on upgrade. The `access.agent_admin_critical_applied`
floor type reaches every platform sink whatever its filter says, once it is
raised.
