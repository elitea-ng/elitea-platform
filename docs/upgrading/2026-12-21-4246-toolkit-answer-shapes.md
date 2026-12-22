# Toolkits: the answer of some tools has a new shape in some cases (#4246, #4248, #4249)

**What changed.**

- GitHub `list_files_in_main_branch`, `list_files_in_bot_branch` and `get_files_from_directory` answered with the error `github.response.resource_exhausted` over 10,000 files or 200,000 characters. They now answer with an object: `files`, `truncated`, `files_shown`, `files_counted` and `message`. Within the limits, the answer is still a plain list.
- GitLab `list_files` and `list_folders` stopped with an error over 1,000 entries. They now answer with an object: `files` or `folders`, `truncated` and `message`. The GitLab organisation toolkit and Confluence `get_page_tree` add a notice after the cut list.
- Postman `get_request_by_path`, `get_request_by_id` and `get_request_script` stopped with an error when the request did not exist. They now answer with `{"success": false, "message": "..."}`. `get_folder` answered a missing folder with a plain text and now uses the same object. A write to a missing item is still an error, and it now names the item.
- Postman `get_collection`, `get_folder` and `search_requests` stopped with an error when items beside each other had the same name. They now show each of these items as `Name (id: ID)`.
- Postman reads redact every request form in the same way. Names stay readable, values show as `<redacted>`, and an empty value stays empty.
- In a pipeline, a Toolkit or MCP node that writes a list or an object to a text variable stopped with `pipeline.result_invalid`. The variable now gets the JSON text. This does not change nodes with structured output.

**Who is affected.** Pipelines and API clients that read the answers of these tools, or that depend on the error to stop.

**What to do.** If a pipeline must stop when a GitHub or GitLab list is cut, check `truncated`. If it must stop when a Postman request is missing, check `success`. Other installations need no action.
