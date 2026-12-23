# Main: the administration step runner and the first three administration tools (#3813, ADR-0064)

**What changed.** The administration MCP endpoint (`POST /mcp/admin`) serves its
first tools: `whoami`, `capabilities` and `explain_refusal`. All three are reads.
Each call runs as a step of the new administration step runner, which asks for an
active elevation on every call and runs the same admission function as the REST
administration routes. Each call writes one audit event with the tool, the view, a
hash of the arguments and the result count, and no result. A person under an active
break-glass elevation can now make one call, `whoami`; every other call is still
refused with `admin_mcp.elevation_active`.

**Off by default.** The endpoint stays off until a global administrator turns on
**Configuration > Agentic Administration > Enable agentic administration**. An
upgrade does not change that setting, and no client can be registered or signed in
without a person doing it, so nothing changes for a deployment that does not use
agentic administration. There is no migration.

**What to do.** Nothing, if you do not use agentic administration. If you do:

- The read limit (*Reads per hour*, 600 by default) is counted per person and per
  client, in memory, by each Main replica. With several replicas the ceiling of a
  deployment is the limit times the replicas.
- A read over the limit raises the security signal `resource.rate_limited`, and
  every refused call raises `access.agent_admin_refused` with a `reason`. If you
  route these signals to a SIEM, add the new reasons to your filters. They are
  listed in the page *Agentic administration*.
- New audit events carry the entity type `admin_read` or `admin_refusal`. The Audit
  Trail shows them like any other event.
