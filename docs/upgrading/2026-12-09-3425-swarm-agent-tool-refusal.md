# Swarm Mode agents cannot be attached as tools (#3425)

**What changed.**

- `PATCH /api/v2/elitea_core/application_relation/prompt_lib/{project_id}/{application_id}/{version_id}`
  (`updateApplicationRelation`) refuses to attach a child version whose
  `meta.internal_tools` lists `swarm`. It answers `400` with the new code
  `agent.swarm_tool_refused` and writes nothing. Swarm agents run only in
  direct chat; the web app already refused the attach in the browser.
- `listApplications` rows gain the optional, read-only `has_swarm`: true
  when the agent's default version has Swarm Mode on. The web **+Agent**
  picker shows such an agent disabled with the reason. Client contract
  1.106.

**Who is affected.** Scripts or integrations that attach agents as tools
through the API: an attach of an agent with Swarm Mode on now fails with the
code above. Relations that already exist are not touched.

**What to do.** Nothing. No migration. To attach such an agent, turn Swarm
Mode off on the version you attach.
