# The desktop app's local agent runs DeepWiki and Inventory tools (#4015)

**What changed.** `executeRemoteToolkitTool` (the desktop app's call of a
saved toolkit's tool) now runs a DeepWiki (`wikis_query`, `wiki_query`) or
Inventory (`inventory_search`) tool in elitea-main, through the same provider
bridge a cloud turn uses, instead of sending it to the cloud worker, which has
no bridge on that path and refused it. The call runs after every check the
route already makes (live local turn, the frozen version's selection,
guardrails, sensitive-tool confirmation, rate limit), as the desktop's own
token, with the toolkit read, type catalogue and provider facade route in
process. Only tools the platform marks read-only run there (today all of
them); another is refused with `remote_tool_unsupported`. A successful answer
is `{"ok": true, "status": "ok", "result": {"output", "toolkit_id",
"toolkit_type", "truncated"}}`, the shape a cloud turn's tool result has.

**Who is affected.** Desktop users whose agents carry these toolkits. API
clients of `executeRemoteToolkitTool` see these calls answered by the
platform rather than refused by the worker. The response shape for every
other toolkit is unchanged.

**What to do.** Nothing. No configuration, contract (`v2.yaml`) or database
migration change.
