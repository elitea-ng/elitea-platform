# Index start refuses a toolkit whose Index data tool is off (#3474)

**What changes.**

- Starting an index (`POST /api/v2/elitea_core/test_toolkit_tool/prompt_lib/{project_id}`
  with `tool_name: index_data`, asynchronous) is now refused with HTTP 400
  when the saved toolkit's `settings.selected_tools` is a non-empty list that
  does not name `index_data`. The body is
  `{"error": "<sentence>", "code": "index.data_tool_not_selected"}`. The
  refusal happens before admission, so the existing index row and its data
  are not changed and no run is created.
- A due index schedule of such a toolkit is skipped (counted as skipped, not
  as a failure) until the tool is selected again.
- An absent or empty `selected_tools` is unrestricted, as before: every tool,
  `index_data` included, is available.

**Who is affected.** Only callers that start indexes through the API for a
toolkit whose owner turned the Index data tool off. Those starts used to be
admitted and then fail in the worker, after the index row had been reset to
In Progress.

**What to do.** Nothing on upgrade. No migration and no configuration. A
script that starts indexes can treat `code: index.data_tool_not_selected` as
"select the Index data tool in the toolkit first".
