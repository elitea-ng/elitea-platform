# Main: grouped read tools of the administration MCP endpoint (#3815, ADR-0064)

**What changed.** The administration MCP endpoint (`POST /mcp/admin`) serves four
grouped read tools: `read_users`, `read_access`, `read_budgets` and `read_security`.
Each tool takes a `view` argument. A view makes one reviewed `GET` of the console, in
the same process, through the route's own gates and handler, with the live
permissions of the person. The list of views is the file `admin_mcp_reads.yaml`.
Each call writes one audit event with the tool, the view and the REST route.

**Personal data.** A view that returns personal data needs the scope
`admin:personal_data` and, for an external client, the setting *Personal data for
external clients* (`personal_data_external`). The setting is off by default and the
upgrade does not change it. These views leave out e-mail addresses and IP addresses
unless the call sends `include`. Main removes any other address from the answer.

**New refusal codes.** `admin_mcp.personal_data_scope_missing`,
`admin_mcp.personal_data_external_off` and `admin_mcp.read_not_found`. The refusals
raise `access.agent_admin_refused` with the reasons `personal_data_scope` and
`personal_data_external`. If you route these signals to a SIEM, add the reasons to
your filters.

**What to do.** Nothing, if you do not use agentic administration. The endpoint stays
off until a global administrator turns it on. There is no migration and no change of
the API contract.
