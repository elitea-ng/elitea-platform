# Agent Evaluation authoring: import, chat turns and dimension drafts (client contract 1.141)

Issues: #4137, #4138, #4139.

What changed: four routes are new under `/api/v2/elitea_core`. They answered 404 before.

| Route | Permissions |
|---|---|
| `POST eval_dataset_import/prompt_lib/{project_id}/{dataset_id}` | evaluation dataset update |
| `GET eval_case_sources/prompt_lib/{project_id}/{application_id}` | evaluation dataset update, chat conversations list, chat messages list |
| `POST eval_dataset_promote/prompt_lib/{project_id}/{dataset_id}` | evaluation dataset update, chat messages list |
| `POST generate_eval_dimensions/prompt_lib/{project_id}` | evaluation dimension create, agent version read |

There is no migration, no new permission and no new setting. An existing role gets the new functions if it has these permissions.

Who is affected:

- API clients that read dataset cases. `source_type` can now be `conversation` as well as `manual` and `import`. The contract already listed all three values.
- API clients that write cases or dimensions. Text with a NUL character now answers 400. Before, the database refused it and the answer was 500.
- Project administrators. A person who can read a chat and update a dataset can copy one question and answer into that dataset, also from a private chat. The dialog says so before the save, and a copy from a private chat needs a confirmation: the dialog asks for it, and an API client must send `confirm_private_copy: true`. Everyone who can read the project's datasets can read the copy, and deleting the chat does not delete it.

The dimension drafts call the model through the LLM gateway and count toward the project's budget. Without a gateway the route answers 503, as the other AI drafts do.

What to do: nothing, unless your roles give the evaluation dataset update permission to people who must not copy chat text into a shared dataset. Then remove that permission from the role.
