# DeepWiki and Inventory toolkits run in agents and chats; source chips in chat answers (#3992, #3993)

**What changed.** The Rust agent worker now runs the `wikis_query` (DeepWiki)
and `inventory_search` (Inventory) toolkits in agents, chats and pipelines.
The worker capability snapshot built into elitea-main lists both types, so the
toolkit type catalogue no longer marks them unavailable (#3982) and the
pickers offer them again. `wiki_query` (the multi-wiki toolkit, which can also
delete wikis) and the Inventory ingestion toolkit `inventory` stay unavailable
to agents and chats.

A call goes from the worker to elitea-main over the existing internal gRPC
listener (`elitea.runtime.v1.InternalToolService`, two new RPCs:
`ListProviderTools` and `InvokeProviderTool`), with the worker's workload
identity and the run's own credential. elitea-main reads the toolkit as the
run's user, in the conversation's project, then runs the provider's existing
facade route in process: the same permission, provider admission, egress
check and toolkit expansion the `/deepwiki` and `/inventory` pages use. For
`wikis_query` that is `models.applications.deepwiki.generate` (the DeepWiki
invoke route's permission; asking a wiki needs it on the web too), and for
`inventory_search` `models.applications.inventory.invoke`. The bridge is never
looser than the web. The
provider's model use is charged to the conversation's project. Toolkit
settings and credentials stay in elitea-main; the worker sends only the
toolkit id, the tool name and the model's arguments. The tool list and
argument schemas are the catalogue's, after type policy and the toolkit's
selected tools, and a call is checked against the same catalogue. The answer
reaches the model as untrusted content, cut at 60 KiB. A call still running
after 30 minutes, or one whose progress can no longer be read, is cancelled on
the provider. Only tools the platform knows to only read (the DeepWiki query
tools and the Inventory search tools) run in parallel and count as read-only
for sub-agent grants.

Chat answers that cite wiki pages (`<wiki_page: key#slug>`) or code
(`<code_source: path:Lx-Ly>`) show source chips under the answer, in normal
chat, the DeepWiki chat and Inventory Ask, through one shared component.

**Who is affected.** Users can attach these toolkits to agents, pipelines and
chats. A run whose user cannot open the toolkit or use the provider's app in
the conversation's project leaves the toolkit out and names it. A run under
the enterprise credential profile, a nested saved agent or pipeline, and the
desktop app's local agent leave provider toolkits out and name them with the
reason (follow-up #4015).

**What to do.** Nothing for most deployments. The worker reaches elitea-main's
platform listener already (for internal tools and MCP); the two new RPCs are on
the same service and the same client allowlist
(`ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS`). A deployment that narrowed that
allowlist to exclude the agent worker leaves these toolkits out of runs. No
configuration, contract (`v2.yaml`) or database migration change. The internal
proto gained two RPCs and their messages (additive). Mobile does not render
source chips yet (#4016).
