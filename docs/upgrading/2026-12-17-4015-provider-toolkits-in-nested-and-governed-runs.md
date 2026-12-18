# DeepWiki and Inventory toolkits run in sub-agents and saved pipelines, and governed runs get their index reads (#4015)

**What changed.** A sub-agent or saved pipeline that an agent, chat or
pipeline calls now runs its DeepWiki (`wikis_query`, `wiki_query`) and
Inventory (`inventory_search`) toolkits through the provider bridge, as the
root's toolkits do since #3992: as the conversation's user, in the
conversation's project, over the existing `InternalToolService` RPCs. Before,
such a toolkit was left out of the nested run with a reason.

A run under the enterprise credential profile (ADR-0039, amendment A1.6 in
elitea-ng/elitea-docs#121) now gets eight read tools of these toolkits:
Inventory `inventory_search`'s `search_knowledge_graph`, `get_entity_details`,
`get_related_entities`, `query_graph` and `list_entity_types`, and DeepWiki
`wikis_query`'s `search_wiki`, `read_wiki_page` and `search_code`. They read
data a generation or ingestion already built, resolve no credential and mint
no model callback, so on a governed run the two wiki searches rank by
keywords. The governed run token gains one audience,
`elitea-provider-tools`, which only the provider bridge's internal handler
accepts, for the run's own project; every public route still refuses the
token. Every other tool (`ask`, `deep_research`, `investigate`, `read_file`,
Inventory `search_code`, `get_entity_content`, `read_source`, every
`wiki_query` tool) stays out of a governed run with ADR-0039's named refusal
`toolkit_not_governable`: the worker admits the toolkit with the allowlisted
tools only, and the bridge refuses the rest by name. A toolkit with none of
them selected is left out with that code. Before, every DeepWiki and
Inventory toolkit was left out of a governed run as one with "no governed
credential adapter yet".

**Who is affected.** Users whose agents call sub-agents or saved pipelines
with these toolkits, and governed deployments, whose agents can now search
and read generated wikis and graphs.

**What to do.** Nothing. Governed deployments need this release's
elitea-main and worker together: a worker from before it leaves the toolkits
out as before. No configuration, contract (`v2.yaml`) or database migration
change; no new internal RPC.
