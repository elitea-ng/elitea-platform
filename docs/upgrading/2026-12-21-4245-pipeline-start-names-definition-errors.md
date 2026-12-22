# A pipeline with a definition error is refused at the start, with the reason

Issues: #4245, #4243, #4242.

What changed:

- Starting a run of a pipeline whose definition the runtime refuses now answers 422 with the code `pipeline.definition_invalid` for these errors: a state default of the wrong type, an LLM input mapping other than `system`, `task`, `chat_history` and `messages`, and an `input`, `output` or mapped variable that is not declared in the state. The message names the node or the state variable. Before, the run started and ended after some seconds with `INVALID_INPUT: The execution input is invalid.` Saving and importing are not changed.
- Other definition errors still end the run with `INVALID_INPUT`. The text is now a sentence about the saved definition, followed by a line that starts with `Details:`.
- An LLM or Decision prompt over 64 KiB ends the run with `PIPELINE_INPUT_LIMIT` and a `Details:` line with the node, the size and the limit. Before, it ended with `INTERNAL`.
- `on_error: continue` and `on_error: error_output` on a Toolkit or MCP node now also apply to a tool that changes data, when the service refused the request (400, 401, 403, 404, 405, 410, 411, 412, 413, 414 or 415) or the request was not sent. Before, the pipeline stopped. Every other failure, also a conflict (409) and a failed validation (422), still stops the pipeline, because a part of the change can be done.

Who is affected: API clients that compare the text of a failed run, and authors of pipelines that set `on_error` on a node that changes data.

What to do: read the error code, not the text. Review pipelines that set `on_error` on such a node if a refused request must stop them. During a rolling upgrade, an old Main shows the earlier texts for a new worker's failures.
