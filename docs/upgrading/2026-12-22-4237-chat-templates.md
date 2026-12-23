# Chat templates, the project model policy and version validation: contract 1.150

Issues: #4237, #4234, #4235, #4245.

What changed:

- Chat templates (#4237). A project keeps up to five chat templates, read at `GET /elitea_core/chat_templates/prompt_lib/{project_id}/templates` (any member who can read the project) and written with `POST`, `PUT .../templates/{template_id}` and `DELETE .../templates/{template_id}`, which need `models.project_settings.edit`. No new permission is added. The tables are `elitea_chat.chat_templates` and `elitea_chat.chat_template_participants`, created by the shared migration `0408_chat_templates.sql` (the limit of five, one default and the unique name are database constraints). Participants are stored as ids and names are read, so no rename or delete needs a migration. The web applies the default template by adding each participant to a new chat through the ordinary add-participant route, so the server's admission for the person who opens the chat decides. The template routes read and save as the person who asks: a participant that a folder hides from that person is not named to them and cannot be put in a template by them.
- `GET /elitea_core/runtime_capabilities` carries an optional boolean `allow_project_own_llms` (#4234, #4235), filled from `ELITEA_ALLOW_PROJECT_OWN_LLMS` when the configurations plane is on. The web dims **Add model** in a project that is not the Public project when it is `false`. A server that does not send it leaves the button as it was.
- `GET /elitea_core/version_validator/...` (#4245) now checks a pipeline's definition with the rules a run applies at its start, and answers `valid: false` with a new `definition_errors` list (`code`, `message`, and where it applies `node`, `field` and `reason`). Before, it answered `valid: true` for a pipeline whose run is refused with `pipeline.definition_invalid`. Agents, and a pipeline with no such error, still answer `valid: true` with an empty list. The validator does not judge a rule only the worker knows (a toolkit argument the tool lacks, a code node's string type, a toolkit that is not attached).

Who is affected: operators running the shared migrations (one new table pair, no change to existing tables); API clients that read `valid` of the version validator and treated it as true for every pipeline.

What to do: run the shared migrations as usual (head 0408). Set `ELITEA_ALLOW_PROJECT_OWN_LLMS=false` only if projects must not hold their own models. Clients that gate on the validator should read `definition_errors` for the reason.
