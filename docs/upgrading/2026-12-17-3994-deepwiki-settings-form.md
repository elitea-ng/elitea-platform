# DeepWiki settings form; the saved planner and Skip tests start a generation (#3994 L8)

**What changed.** The DeepWiki settings panel is a form for the six common
settings (repository, branch, chat model, embedding model, planner, skip
tests) above an **Advanced JSON** section that holds the raw document. Both
edit one document; a field writes back under the key it was read from
(`github_repository`, `active_branch`, … are kept), and a new value goes
under the plain key (`repository`, `branch`, `llm_model`, `embedding_model`,
`planner_type`, `exclude_tests`).

A generation started from the page now takes its planner and Skip tests from
the **Generate wiki** options, which start on the saved `planner_type` (or
`planner_mode`) and `exclude_tests`. Those three keys are no longer copied
into the invocation's `configuration.parameters`: they travel only as run
arguments. Before, a saved `exclude_tests: true` in the configuration
overruled a run that turned Skip tests off, because the provider merges a
run argument over a configured one only when it is truthy.

**Who is affected.** Users of the DeepWiki page. API callers that start
`generate_wiki` themselves are not affected.

**What to do.** Nothing. Settings saved by the JSON editor read the same in
the form.
