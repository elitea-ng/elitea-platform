# Inventory `inventory_search` gains `read_file`, `search_code` and `get_entity_content` (#4008)

**What changed.** A new Inventory descriptor revision, `legacy-v3`, adds
`read_file` (`path`, `source`, `line_start`, `line_end`) and `search_code`
(`query`, `source`, `path_glob`, `max_results`) and `get_entity_content`
(`entity_name`) to the `inventory_search` toolkit, the tools Inventory Ask
(#3974) already used inside `investigate`.
The host serves `legacy-v3`; `legacy-v2` stays as a fixture.

For these three tools elitea-main resolves the Inventory toolkit's sources per
call, exactly as for `investigate`: admitted toolkit, allowed type, egress
allowlist, then decrypt, in memory only. A caller-supplied `expanded_sources`
never crosses. An `inventory_search` toolkit's call resolves the sources of
the Inventory toolkit it names in `inventory_toolkit` (one hop, same project),
which also lets `investigate` read files when an agent calls it through the
bridge. The permission is the Inventory invoke permission Ask takes. The
engine reads with Ask's reader, scope, ACL and size limits, wraps the text in
the untrusted envelope, and removes the clone before it answers: nothing is
stored. All three are read-only. None is available to a governed run.

**Who is affected.** Agents, chats and API callers of `inventory_search`. A
toolkit with an empty tool selection offers the new tools on its own.

**What to do.** Nothing. The deployment's Inventory engine and host must be
from this release for the tools to answer. No contract (`v2.yaml`) or
migration change. The `inventory` (ingestion) family's own
`get_entity_content` is unchanged: it still returns the location only.
