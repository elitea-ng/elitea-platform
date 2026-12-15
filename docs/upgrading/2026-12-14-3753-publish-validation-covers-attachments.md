# Agents: the publish validation token covers attachments (#3753, #3755)

**What changed.** The validation token that `POST .../publish` accepts in place
of a fresh check was bound to the version's name, instructions, welcome
message, agent type, conversation starters and LLM settings. It is now bound to
everything the check looked at: the attached skills (skill and pinned skill
version), the tool and toolkit mappings with their settings and selected tools,
every sub-agent version reachable through them (with its own row, five levels
deep like the check), and the run-affecting `meta` keys `internal_tools`,
`step_limit`, `run_caps`, `output_contract`, `lazy_tools_mode` and `variables`.
Display keys such as `icon_meta` are not part of it. A publish with a token
issued before any of these changed is refused with 400
`validation_token_invalid` ("The agent changed after the validation token was
issued"). The skill-text scan at publish time stays.

The validation result's findings about a model now carry `context`: the agent's
own as `agent: <name> (<version>), model: <model>`, a sub-agent's as
`sub-agent: <name> (<version>), model: <model>`. The 422 that the publish
route answers without a token forwards `context` too. No contract change: the
field already existed.

**Who is affected.** API clients and integrations that validate, then change
the agent, then publish with the token. Every token issued before the upgrade
goes stale once and is refused the same way.

**What to do.** Nothing on upgrade. Clients that attach skills, toolkits or
sub-agents between the validation and the publish validate again first.
