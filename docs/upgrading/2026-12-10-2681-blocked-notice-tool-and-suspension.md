# Blocked notice: suspended starts and tool-call refusals (#2681, ADR-0058 E6.9)

**What changed.**

- A chat start, continue or regenerate that an active suspension refuses
  (HTTP 409 `execution_suspended`) now also carries
  `blocked_notice: {"kind": "suspended", "reported": <bool>}`. `reported`
  follows the security signals `disclosure_text`. The other fields of the
  body (`code`, `scope`, `scope_key`, `suspension_id`) are unchanged; the
  notice names none of them.
- Before an `agent_tool_error` frame is stored for the browser, Main admits
  its `response_metadata.blocked_notice` only with the kind `tool_denied`,
  `approval_rejected` or `egress_refused`, a reference of 32 lower-case hex
  characters, and `reported`. Any other kind, any other field, and a notice
  on any other frame type are removed. The worker does not set these
  notices yet (issue 3510), so existing frames are unchanged.

**Who is affected.** A client that reads the start refusal body sees one new
member. Nothing else changes.

**What to do.** Nothing.
