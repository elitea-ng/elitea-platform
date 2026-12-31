# Tool categories: the read tools of the office and wiki toolkits are declared `read`

What changed: the tool category contract (`elitea.tool-categories.v1`, ADR-0041, ADR-0080) now declares a category for the tools of the Jira, Confluence, wiki, Spreadsheet (`xlsx`), Word (`docx`) and PowerPoint (`pptx`) toolkits. The tools that create or edit a record in the connected system are declared `write`. That is the category an undeclared tool already had, so no approval changes for them. The tools that only read are declared `read`:

- `wikis_query`: `read_wiki_page`, `search_symbols`.
- `wiki_query`: `list_wikis`.
- `xlsx`: `list_sheets`, `read_range`, `sheet_to_markdown`.
- `docx`: `read_document`, `list_placeholders`.
- `pptx`: `list_placeholders`, `design_check`, `to_markdown`.

Tools that notify people, publish, remove something, take a raw request, or call a model stay undeclared and keep asking: for example `execute_generic_rq`, `execute_generic_confluence`, `delete_sheet`, `clear_range`, `delete_slide`, `fill_template`, `translate_presentation`, and the wiki `ask` and `deep_research` tools.

Who is affected: only an administrator whose approval policy names exactly one of `write` and `read` for a risk tier. With the default policy (`delete`, `external_send` and `payment` at the high and critical tiers, nothing at the low and medium tiers) no prompt changes at any tier. Under a policy that names `write` and not `read`, the listed read tools no longer ask at that tier. Under a policy that names `read` and not `write` (unusual), they start to ask. Everything else asks as before. Two side effects of the same change: the team import setup plan and the agent proposal review show these tools as `read`, and an unattended webhook grant that names one of these tools is refused at the start of the run (a grant can only name `write` and `external_send` tools); remove the tool from the grant, because the tool no longer pauses.

What to do: nothing, unless a policy that names `write` should keep asking for these read tools. In that case add `read` to the same tier in Administration, Approval policy.
