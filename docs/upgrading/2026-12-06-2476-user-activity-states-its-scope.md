# User activity states its scope; the audit search matches what it names (#2476, ADR-0058 E10.4a)

**What changes.**

- The `search` parameter of the four Audit Trail reads
  (`/api/v2/elitea_core/audit`, `audit_traces`, `audit_heatmap`,
  `audit_trace_heatmap`) matches the action, the entity name, the HTTP route
  and the account's current email. It no longer matches `tool_name` or
  `model_name`, which no current writer fills.
- `%`, `_` and `\` in the search term match themselves. Before, `%` matched
  every row and `_` any one character.
- The User activity drawer on the Users page says what it covers
  (administrative and security-relevant actions) and links to the docs. The
  search boxes of the Audit Trail and of both activity drawers name the
  searched fields.

**Who is affected.** Anyone who searches the Audit Trail for a tool or model
name, or with `%` or `_` as a wildcard, through the page or the API.

**What to do.** Nothing. Search by action, entity name or route instead of a
tool or model name.
