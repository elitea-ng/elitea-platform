# Agents: the publish validation token covers attachments (#3753, #3755)

**What changed.** The validation token that `POST .../publish` accepts in place
of a fresh check was bound to the version row only. It is now bound to
everything the check reads: the version row and the application's name and
description, the tag names, the application variables (name and value), the
attached skills (agent entity type: skill, pinned version and its text), the
tool and toolkit mappings with their settings and selected tools, every
non-pipeline sub-agent reachable through them (edge, name, instructions, agent
type, llm_settings, its application row and its skills, five levels deep like
the check), and the run-affecting `meta` keys `internal_tools`, `step_limit`,
`run_caps`, `output_contract`, `lazy_tools_mode` and `variables`. Display keys
such as `icon_meta`, and the contents of pipeline sub-agents, are not part of
it. A publish with a token issued before any of these changed is refused with
400 `validation_token_invalid` ("The agent changed after the validation token
was issued"). A token is also withheld when the agent changes while the check
runs. The skill-text scan at publish time stays.

The validation result's findings about a model now carry `context`: the agent's
own findings carry `agent: <name> (<version>)`, and its model findings add
`, model: <model>`; a sub-agent's model findings read
`sub-agent: <name> (<version>), model: <model>`. The 422 that the publish
route answers without a token forwards `context` too. No contract change: the
field already existed.

**Who is affected.** API clients and integrations that validate, then change
the agent, then publish with the token. Every token issued before the upgrade
goes stale once and is refused the same way.

**What to do.** Nothing on upgrade. Clients that attach skills, toolkits or
sub-agents between the validation and the publish validate again first.
