# Toolkits: a Remote MCP toolkit is refused without a server URL (#3950)

**What changed.** `POST /elitea_core/tools/prompt_lib/{project_id}` and
`PUT /elitea_core/tool/prompt_lib/{project_id}/{toolkit_id}` now answer 400 for
a toolkit of type `mcp` (Remote MCP) whose `settings.url` is absent, null, not
a string or blank. Nothing is written. The body is the field-error shape these
routes already send for a file-store toolkit without a bucket:
`{"error": "the MCP needs a server URL", "valid": false, "settings_errors":
[{"loc": ["settings", "url"], "msg": "Enter the URL of the MCP server.",
"type": "value_error", "code": "missing_url"}]}`. A create with no `settings`
at all, and an update that changes a toolkit's type to `mcp` without sending
settings (judged on the stored settings), are refused the same way. A rename
that sends no settings is not judged. Pre-built MCP types (`mcp_<server>`) are
not affected: their catalogue entry supplies the URL. The served `mcp` schema
has always listed `url` in `required`; before, nothing enforced it, and the web
form created such a toolkit with `url: ""`.

The served `mcp` schema also gains `description` texts for `timeout`,
`enable_caching` and `cache_ttl`, which the form shows as tooltips.

**Who is affected.** API clients and scripts that create or update Remote MCP
toolkits without a URL. Existing toolkits saved with an empty URL stay as they
are and still load; the next save of their settings must add a URL.

**What to do.** Send `settings.url` when creating a Remote MCP toolkit, and
give any stored Remote MCP toolkit with an empty URL a URL (or delete it). No
configuration, migration or contract change: the 400 body is the extension the
`createToolkit` and `updateToolkit` error responses already allow.
