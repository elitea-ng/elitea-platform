# Evaluation runs: the version must belong to the agent (#3455)

**What changed.** Starting an evaluation run, from the run route or a release gate, now checks that the agent is in the project and that `application_version_id` is a version of that agent. A request that fails the check answers HTTP 400, with the code `evaluation.agent_not_in_project` or `evaluation.version_not_of_agent` in the body, and creates no run. Before, the platform stored the pair as sent. A request that names a version and no agent is not checked.

**Who is affected.** Callers of the evaluation run API that pair an agent id with a version of another agent, or with an agent id of another project. The web app and release gates send matching pairs.

**What to do.** Send the id of the agent that owns the version. If you handle errors by code, handle the two new codes. No migration, setting or client update is needed.
