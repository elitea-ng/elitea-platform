# Main and worker: the panel of the console assistant (#3831, ADR-0064)

**What changed.** The console gains an assistant panel. A signed-in administrator opens
a panel, asks questions, and the assistant reads how the platform is set up and makes
plans that the person applies in the console. Main serves three routes under
`/api/v2/console/assistant` (open a panel, close it, start a turn) and one events route.
The capability document `GET /api/v2/console/capabilities` has a new required boolean,
`assistant_available`, which says whether the panel could be opened now. The assistant
stays off until a global administrator turns on agentic administration and the assistant
in Configuration.

**Migration.** Shared migration `0450_console_assistant_panels.sql` is additive and
idempotent. It adds the tables `elitea_auth.admin_assistant_panels` and
`elitea_auth.admin_assistant_turns`, the column `panel_id` (with an index) on
`elitea_auth.admin_assistant_grants`, and nothing is changed or removed. Rolling main
back leaves the tables unused.

**Roll out main and the worker together.** A turn runs on the Rust worker, which asks
main for the assistant's grant when it redeems the run. A worker that does not know the
grant field does not list it, and main refuses the redemption of an assistant run that
did not accept it. A person on that combination sees the first question of a panel fail
with an error, and nothing runs. A new worker with an old main has no panel to serve.
Deploy the new main and the new worker in one release.

**What to do.** Nothing, if you do not use the assistant. There is a new error code,
`admin_assistant.turn_pending` (HTTP 409, retry in a moment), for a question sent while
the previous one is still starting.
