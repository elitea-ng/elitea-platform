# Agents: a nested agent can pause under a parent with its own tools (#4112)

**What changed.** The worker refused every turn of an agent that holds its
own toolkits or internal tools beside a nested agent that "can pause"
(`native_agent.unsupported_capability`, "nested HITL pauses require an
application-only delegation set", shown as "Configuration type is not
supported."). It also counted every internal tool of the nested agent,
`planner` included, as a pause. Both rules are gone (ADR-0045 Amendment 1,
story C0):

- Only `ask_user`, a sensitive tool that needs an approval and a toolkit that
  needs delegated authorization make a nested agent pause. `planner` and the
  other internal tools do not.
- When a nested agent (or a saved pipeline the agent calls) pauses, its parent
  makes no later call of that model turn. The calls it had made are kept in the
  session and are not repeated. The calls it had not made run once after the
  child, under the worker's dispatch journal: a call whose outcome was recorded
  by an earlier attempt of the same answer is served, and a call recorded only
  as dispatched is answered "may have started" and never repeated.
- A refused delegation (for example past the delegation depth limit) names the
  nested agent and its tool in the result the calling agent reads.

**Who must act.** Nobody. No setting, migration or contract changes. Agents
that were refused before (for example the factory team's lead) now run.
Deployments that kept nested agents free of internal tools, MCP toolkits and
sensitive action tools as a workaround can drop it.

**Rolling deploys.** A run paused by a new worker under such a parent is
resumed only by a new worker. An older worker refuses the parent at assembly,
as before, so it never continues the paused turn.
