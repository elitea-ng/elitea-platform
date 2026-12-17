# DeepWiki and Inventory toolkits run in sub-agents and saved pipelines; governed runs name why they cannot (#4015)

**What changed.** A sub-agent or saved pipeline that an agent, chat or
pipeline calls now runs its DeepWiki (`wikis_query`, `wiki_query`) and
Inventory (`inventory_search`) toolkits through the provider bridge, as the
root's toolkits do since #3992: as the conversation's user, in the
conversation's project, over the existing `InternalToolService` RPCs. Before,
such a toolkit was left out of the nested run with a reason.

A run under the enterprise credential profile (ADR-0039) still leaves these
toolkits out, now with ADR-0039's named refusal (`toolkit_not_governable`)
and a reason that says why: a governed run's token reaches only the model
gateway and the run's own artifacts (ADR-0039 A1.4), so the bridge cannot act
on the provider's routes for it. Before, it read "has no governed credential
adapter yet", which is not why.

**Who is affected.** Users whose agents call sub-agents or saved pipelines
with these toolkits. Governed deployments see a different sentence on the
same left-out toolkit.

**What to do.** Nothing. No configuration, contract (`v2.yaml`) or database
migration change; no new internal RPC.
