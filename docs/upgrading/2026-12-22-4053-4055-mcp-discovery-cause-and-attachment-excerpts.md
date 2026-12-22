# MCP discovery causes, description length on every MCP type, attachment excerpts (#4053, #4055)

**What changed.**

- The tool list a saved Remote MCP reads when its page opens now names the
  cause of a failed discovery with the sentences **Load Tools** uses: host not
  reached, refused connection, secure connection failed, no TLS, timeout, or the
  server's HTTP status. The worker sends the cause as typed fields
  (`discovery_cause`, `discovery_http_status`) on `RuntimeErrorV1`; the answer is
  503 with the reason `toolkit.mcp_host_unreachable`, `toolkit.mcp_not_tls`,
  `toolkit.mcp_tls_untrusted`, `toolkit.mcp_timeout`,
  `toolkit.mcp_connection_refused`, `toolkit.mcp_connection_closed` or
  `toolkit.mcp_http_status`. A host this deployment refuses to connect to
  answers exactly as a host that does not resolve. A worker sends the cause only to a Main that advertises the capability
  `runtime.toolkit_discovery_cause.v1`; to an older Main, and from an older
  worker, the answer keeps the general discovery message and `discovery_failed`.
- Every MCP type, the pre-built `mcp_*` ones included, has **Max Tool
  Description Length** (`max_tool_description_length`), saved and passed to the
  runtime like **Selected Tools**. The earlier note on #3952 said the pre-built
  types lacked it; this release adds it.
- A document that is too large for a stored row (over 30 KiB), or that the
  platform could only partly extract, is now stored as an excerpt of at most
  16 KiB that ends in a note saying it is cut, so a follow-up question about its
  first pages can be answered. Before, later turns carried only its name.

**Who is affected.** Chat and toolkit users of the web, desktop and mobile
apps; no client change. API clients that read the reason of a failed available
tools request meet the new reason strings (the field was already a free string).

**What to do.** Nothing is required: either side may be older during a rollout, because
the new protobuf fields travel only on claims whose Main advertises the
capability. No configuration or migration change. A document whose text is
between 30 and 32 KiB used to be kept whole when its row fitted; it is now kept
as an excerpt.
