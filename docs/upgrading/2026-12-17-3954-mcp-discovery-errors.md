# Toolkit tool lists and MCP Load Tools: failures say why (#3954)

**What changed.**

- `GET /api/v2/elitea_core/toolkit_available_tools/prompt_lib/{project_id}/{toolkit_id}`
  answered `500` for every discovery the worker settled as failed. It now
  answers a status and a `reason` that say what failed, with `error` as a
  sentence for the person reading it:

  | Status | `reason` | When |
  | --- | --- | --- |
  | 422 | `mcp_url_missing` | A Remote MCP (`mcp`) whose saved settings have no server URL (one stored before saves began refusing that with `400 missing_url`, #3950). No worker job is started. The web app words both the same way. |
  | 503 | `discovery_failed` | The toolkit's server, or a service the run needs, could not be reached or did not answer. |
  | 503 | `discovery_timeout` | The discovery ran out of time. |
  | 422 | `invalid_toolkit_settings` | The worker refused the saved settings. |
  | 403 | `authorization_failed` | The toolkit's credentials were refused. |
  | 422 | `unsupported_tool` | This deployment's worker cannot list the toolkit's tools. |
  | 503 | `discovery_busy` | The platform had no capacity for the run. |

  The body keeps `ok: false` and, like any error the server logs, carries
  `support_ref` (also in the `X-Elitea-Support-Ref` header), so an operator
  can find the worker's own failure. The web and desktop apps show their own
  translated sentence for each `reason` and offer no **Retry** for
  `mcp_url_missing`, `invalid_toolkit_settings` and `unsupported_tool`,
  which only a settings change can fix. An internal or unrecognised failure
  is still a `500` with a support reference. Every status above was already listed for
  the route in the published contract.

- `POST /api/v2/elitea_core/mcp_sync_tools/prompt_lib/{project_id}` (**Load
  Tools**) still answers `200` with `success: false` on a failed discovery,
  but `error` now names the cause instead of always saying `MCP tool discovery
  failed`: a host name that does not resolve or a host or port that is not a
  permitted destination (one sentence for all of them, so the answer reveals
  nothing about internal names), a refused connection, a TLS certificate that
  is not trusted, an `https` URL whose port does not serve TLS, no answer within the timeout, or the HTTP status the MCP server
  answered (for example 404 for a wrong path). A cause the server cannot name
  keeps the old sentence. The cause's own text is never relayed.

**Who is affected.** A client that matched the exact `500` of
`toolkit_available_tools`, or the exact `MCP tool discovery failed` string,
sees the new statuses and sentences. The web, desktop and mobile apps need no
change: the web and desktop apps show the reason in every tool-list banner
(toolkit form, Test Settings and the pipeline editor's tool pickers),
and the mobile app treats 403, 422 and 503 as "no tool list" as before.

No migration, configuration or contract version change.
