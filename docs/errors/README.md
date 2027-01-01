# What broke: error codes

Generated from `libs/go/faults/registry/*.json` by `go generate ./libs/go/faults`. Do not edit by hand.

Every warning or error a person should read is one **fault line**: a plain sentence (`msg`), a stable
`code` from this list, the ids involved, a `support_ref`, and the cause chain (`cause`), made safe by type.
Panics and unexpected errors also carry a bounded stack (Go `stack`, Rust `backtrace`).

## For operators: reading the logs

- **support_ref.** Inside a run it is the `execution_id`; outside a run it is a reference Main generates for the
  request and returns in the `X-Elitea-Support-Ref` header and in every JSON error body. Search the logs for it.
  A client-supplied `X-Request-Id` or `X-Elitea-Support-Ref` is never used as the support reference.
- **Outages are one line each way.** When Main loses a dependency it logs one WARN (for example
  `dependency.database_unavailable`) and, when the dependency is back, one INFO with the outage length. While
  that outage is reported, a background runner's failures caused by the same dependency are logged at **DEBUG**,
  not ERROR, so the outage is not buried under per-cycle lines. Do not look for per-runner ERRORs during a reported
  outage; the WARN is the line.
- **Outside a reported outage,** a runner that keeps failing logs `runner.cycle_failed` at ERROR at most once a
  minute, with `suppressed` counting the failures not logged since the previous line. A slow query that times
  out every cycle therefore shows once a minute with its count, never silently.
- **Worker logs** are JSON lines on stdout, one object per event, without span timing. For performance evidence
  start the Worker with `ELITEA_RUST_SPAN_TIMING=stderr`; the span close lines then go to stderr.

## Codes

### admin

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `admin.admission_undecidable` | The administration gates could not tell which action this request is, so it was refused. | Name the action in full, or make the change in the console. | both | no | elitea-main |
| `admin.permission_not_held` | The person this call acts for does not hold the permission this action needs, so it was refused. | Ask an administrator for a role that holds the permission. | both | no | elitea-main |
| `admin.scope_missing` | This agent client was not granted the scope this action needs, so it was refused. | Connect the client again and grant the scope on the consent page. | both | no | elitea-main |

### admin_assistant

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `admin_assistant.elevation_active` | The console assistant does not work while a break-glass elevation of this person is running. | End the elevation in the console, then ask the assistant again. | both | no | elitea-main |
| `admin_assistant.grant_invalid` | The console assistant's grant for this turn is unknown, has ended or was revoked, so the call was refused. | Ask the assistant again; it asks for a new grant. | both | no | elitea-main |
| `admin_assistant.grant_not_accepted` | The grant of the console assistant is accepted by its own tool calls and by no other request, so this request was refused. | Send the request with the credential of the signed-in person or the token it needs. | both | no | elitea-main |
| `admin_assistant.not_ready` | The console assistant is not ready on this deployment yet, so it could not be opened. | Try again in a minute. If it stays so, ask an operator to check the start-up log. | both | yes | elitea-main |
| `admin_assistant.panel_closed` | This assistant panel was closed or ran out of its fifteen minutes, so no turn can start in it. | Open the assistant again. | both | no | elitea-main |
| `admin_assistant.person_unavailable` | The person this assistant turn acts for is suspended or was removed, so the call was refused. | Ask a user administrator to restore the account. | both | no | elitea-main |
| `admin_assistant.sealed_session` | The console assistant does not open in a sealed session. | Repair the sign-in as the sealed session asks, then sign in again. | both | no | elitea-main |
| `admin_assistant.session_ended` | The browser sign-in this assistant turn was started from has ended, so the call was refused. | Sign in again and open the assistant. | both | no | elitea-main |
| `admin_assistant.switched_off` | The console assistant is switched off on this deployment, so the call was refused. | Ask a global administrator to switch it on in Configuration. | both | no | elitea-main |
| `admin_assistant.tool_not_offered` | This administration tool is not offered to the assistant, so nothing was run. | Make the change in the console. The assistant reads and makes plans; a person applies them. | both | no | elitea-main |
| `admin_assistant.turn_pending` | The assistant is still starting the last turn of this panel, so a new turn was not started. | Wait a moment, then send the question again. | both | yes | elitea-main |
| `admin_assistant.wrong_person` | The grant of this assistant turn belongs to another person, so the call was refused. | Ask the assistant again from your own session. | both | no | elitea-main |

### admin_mcp

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `admin_mcp.arguments_invalid` | The tool arguments are not valid for this tool, so nothing was run. | Send the arguments the tool's input schema describes. | both | no | elitea-main |
| `admin_mcp.audit_unavailable` | The administration step could not be recorded in the audit trail, so nothing was returned. | Try again; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `admin_mcp.credential_required` | The administration MCP endpoint needs a bearer token of a signed-in MCP client. | Connect the client again and sign in. | both | no | elitea-main |
| `admin_mcp.disabled` | Agentic administration is switched off on this deployment. | Ask a global administrator to enable it in Configuration. | both | no | elitea-main |
| `admin_mcp.elevation_active` | An agent cannot act for a person who holds an active break-glass elevation. | End the elevation in the console, then try again. | both | no | elitea-main |
| `admin_mcp.header_mismatch` | A required MCP request header is missing or does not match the message, so the request was refused. | Update the client; it must send the MCP headers of the protocol version it uses. | both | no | elitea-main |
| `admin_mcp.invalid_request` | The request is not one valid MCP message. | Send one message per request, in the form of the protocol version the client uses. | both | no | elitea-main |
| `admin_mcp.method_not_allowed` | The administration MCP endpoint answers POST requests only. | Use a client that supports the streamable HTTP transport without a server stream. | both | no | elitea-main |
| `admin_mcp.method_unknown` | The administration MCP endpoint does not support this method. | Use only the methods the endpoint announces. | both | no | elitea-main |
| `admin_mcp.no_administration_access` | No administration permission of this person is covered by the scopes this client was granted, so no tool is available. | Connect the client again with a scope for an area the person administers. | both | no | elitea-main |
| `admin_mcp.origin_refused` | The request came from a web origin this endpoint does not accept, so it was refused. | Register the https redirect address of the hosted client, or connect from a client that runs on your computer. | both | no | elitea-main |
| `admin_mcp.personal_data_external_off` | This view returns personal data, and this deployment does not allow personal data reads for external clients. | Ask a global administrator to allow personal data reads for external clients in Configuration, or read a view without personal data. | both | no | elitea-main |
| `admin_mcp.personal_data_scope_missing` | This view returns personal data, and this client was not granted the personal data scope. | Connect the client again and allow personal data on the consent page. | both | no | elitea-main |
| `admin_mcp.plan_applying` | Another apply of this plan is still running. | Wait a minute, then call the tool again. | both | yes | elitea-main |
| `admin_mcp.plan_approval_changed` | The plan changed after it was approved, so the approval does not count. | Open the plan page in the console, read it again and approve it again. | both | no | elitea-main |
| `admin_mcp.plan_approval_expired` | The approval of this plan is older than five minutes. | Open the plan page in the console, sign in again and approve the plan again, then call the tool again. | both | no | elitea-main |
| `admin_mcp.plan_approval_off` | Applying critical plans from a client is switched off on this platform. | Apply the plan in the console. | both | no | elitea-main |
| `admin_mcp.plan_approval_other_grant` | This approval was given for another client, another sign-in of the client or another person. | Apply the plan from the client that made it, or apply it in the console. | both | no | elitea-main |
| `admin_mcp.plan_approval_other_person` | This plan belongs to another person. | Ask the person who made the plan to approve it. | both | no | elitea-main |
| `admin_mcp.plan_approval_required` | This critical plan needs your approval, given on its page in the console after a new sign-in. | Open the plan page in the console, sign in again and approve the plan, then call the tool again. | both | no | elitea-main |
| `admin_mcp.plan_approval_sign_in_refused` | The new sign-in did not prove that you are here now. | Sign in again from the plan page. | both | no | elitea-main |
| `admin_mcp.plan_approval_sign_in_reused` | This sign-in already approved another plan. | Sign in again and approve this plan. | both | no | elitea-main |
| `admin_mcp.plan_approval_unavailable` | The approval of critical plans cannot be given now. | Try again later, or apply the plan in the console. | both | yes | elitea-main |
| `admin_mcp.plan_approval_used` | The approval of this plan was used already; an approval counts once. | Open the plan page in the console and approve the plan again. | both | no | elitea-main |
| `admin_mcp.plan_browser_only` | The page of a plan takes a signed-in browser session only. | Sign in to the console in a browser and open the plan again. | both | no | elitea-main |
| `admin_mcp.plan_cap_reached` | There are too many open plans, so no new plan was made. | Discard plans you no longer need, or wait for them to expire. | both | no | elitea-main |
| `admin_mcp.plan_changed` | This plan is not as it was when the page was opened, so nothing was confirmed or applied. | Read the plan again, then decide. | both | no | elitea-main |
| `admin_mcp.plan_confirmation_required` | This plan needs a confirmation that only you can give in the console. | Open the plan page in the console, confirm it there, then call the tool again. | both | no | elitea-main |
| `admin_mcp.plan_console_only` | This plan has a step that only the console applies. | Apply the plan in the console. | both | no | elitea-main |
| `admin_mcp.plan_decision_invalid` | The confirmation of the plan could not be read, so nothing was confirmed or applied. | Reload the plan page and try again. | both | no | elitea-main |
| `admin_mcp.plan_name_mismatch` | The name you typed is not the name of what this plan changes, so nothing was confirmed or applied. | Type the name as the plan page shows it. | both | no | elitea-main |
| `admin_mcp.plan_not_confirmable` | This plan is not confirmed or applied this way. | Open the plan page in the console and use the action it offers. | both | no | elitea-main |
| `admin_mcp.plan_not_found` | No plan of yours has this identifier, or it was removed. | Check the identifier, or make a new plan. | both | no | elitea-main |
| `admin_mcp.plan_not_ready` | This plan still waits for a value that only you can enter on its page in the console. | Open the plan page in the console and fill in what is missing. | both | no | elitea-main |
| `admin_mcp.plan_other_client` | This plan was made by another client or another sign-in, so this client cannot apply it. | Apply it from the console, or make a new plan with this client. | both | no | elitea-main |
| `admin_mcp.plan_outcome_unknown` | The apply of this plan was interrupted while a step ran, and it is not known whether that step finished, so the plan stopped. | Check the console for that change, then make a new plan from the current state. | both | no | elitea-main |
| `admin_mcp.plan_page_unavailable` | The plan could not be read or changed now. | Reload the plan page; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `admin_mcp.plan_rate_limited` | This client made too many plans or applies in the last hour, so this call was refused. | Wait the time the answer names, then call the tool again. | both | yes | elitea-main |
| `admin_mcp.plan_stale` | This plan is out of date, because who you are or what it would change is no longer as it was when the plan was made, so it was expired. | Make a new plan from the current state. | both | no | elitea-main |
| `admin_mcp.plan_step_failed` | A step of this plan failed, so the plan stopped and the steps after it did not run. | Read the plan to see what ran, then make a new plan from the current state. | both | no | elitea-main |
| `admin_mcp.plan_terminal` | This plan has ended and cannot be applied again. | Read the plan to see what ran, then make a new plan from the current state. | both | no | elitea-main |
| `admin_mcp.prompt_unknown` | There is no administration prompt with this name for this client, or its argument is not valid. | List the prompts again, use a name from the list and send only the arguments it names. | both | no | elitea-main |
| `admin_mcp.protocol_version_unsupported` | The client asked for an MCP protocol version this endpoint does not support. | Update the client to a version the answer lists as supported. | both | no | elitea-main |
| `admin_mcp.read_not_found` | The record this read names does not exist, or you may not see it. | Check the identifier and read a list view to find the right one. | both | no | elitea-main |
| `admin_mcp.read_rate_limited` | This client made too many administration reads in the last hour, so this read was refused. | Wait the time the answer names, then call the tool again. | both | yes | elitea-main |
| `admin_mcp.refusal_not_found` | No refused request of yours has that request id, so there is nothing to explain. | Check the request id of the refused call and ask again. | both | no | elitea-main |
| `admin_mcp.request_state_invalid` | The answer does not match an open question of this plan, so nothing was confirmed or applied. | Call apply_plan again without the answer and take the new question to the person. | both | no | elitea-main |
| `admin_mcp.reserved_account` | The reserved break-glass account cannot be used by an agent. | Sign in with your own administrator account. | both | no | elitea-main |
| `admin_mcp.resource_unknown` | There is no administration resource with this address for this client. | List the resources again and use an address from the list. | both | no | elitea-main |
| `admin_mcp.session_ended` | The sign-in of this client has ended, was revoked, or its client is switched off. | Connect the client again and sign in. | both | no | elitea-main |
| `admin_mcp.slot_reference_refused` | This stored secret cannot be used here, so the slot is as it was. | Enter the secret itself, or ask an administrator who may read stored secrets. | both | no | elitea-main |
| `admin_mcp.slot_value_invalid` | This value cannot be stored: it is empty, too long, or not plain text, so the slot is as it was. | Enter the secret itself, or choose a secret that is already stored. | both | no | elitea-main |
| `admin_mcp.slots_unavailable` | This deployment has no key to protect a credential with, so none can be entered for a plan. | Ask the platform team to set the vault master key. | both | no | elitea-main |
| `admin_mcp.step_credential_refused` | This credential cannot run an administration step, so it was refused. | Use an administration MCP client, the assistant or the console. | both | no | elitea-main |
| `admin_mcp.token_not_accepted` | The credential was not issued for the administration MCP endpoint, so it was refused. | Connect the client to this endpoint and sign in; a personal access token or an app token does not work here. | both | no | elitea-main |
| `admin_mcp.token_rejected` | The access token is not valid or has expired. | Let the client refresh its token, or connect it again. | both | yes | elitea-main |
| `admin_mcp.tool_failed` | The administration tool could not complete, so nothing was returned. | Try again; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `admin_mcp.tool_unknown` | There is no administration tool with this name for this client. | List the tools again and use a name from the list. | both | no | elitea-main |
| `admin_mcp.writes_disabled` | Changes through the administration endpoint are switched off on this deployment, so the plan was not touched. | Ask a global administrator to turn on writes in the agentic administration settings, or make the change in the console. | both | no | elitea-main |

### agent

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `agent.export_too_large` | This agent uses more attached agents and pipelines, counted with the ones they use in turn, than one export can carry, so nothing was exported. | Export the open version only, or export some of the attached agents and pipelines on their own. | user | no | elitea-main |
| `agent.swarm_tool_refused` | An agent with Swarm Mode on cannot be attached as a tool of another agent or pipeline, because swarm agents run only in direct chat. | Turn Swarm Mode off on that agent before you attach it, or chat with it directly. | user | no | elitea-main |

### agent_delivery

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `agent_delivery.retained_no_ack` | The Worker left this run's command unacknowledged, so the command bus delivers it again after a delay and the run continues from its last checkpoint. | Nothing while it settles; if the same run repeats this line, read result_code and the lines before it. | operator | yes | elitea-worker-rust |
| `agent_delivery.terminal_abandoned` | The Worker stopped redelivering an agent command because Main kept refusing its terminal output with an answer that cannot succeed. | Find the run by support_ref and read the Main lines for it: the run is not settled by the Worker, so stop or retry it. The command is dead-lettered and counted in elitea_worker_terminal_recoveries_abandoned_total. | operator | no | elitea-worker-rust |

### agent_output

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `agent_output.invalid_configuration` | The Worker's output delivery settings are invalid, so this run's output could not be prepared. | Check the Worker's output and spool settings, then restart the Worker. | operator | no | elitea-worker-rust |
| `agent_output.invalid_durable_state` | This run's saved output failed the Worker's validation, so it was not sent. | Report the support reference to the platform team; the run's saved output is kept for inspection. | operator | no | elitea-worker-rust |
| `agent_output.resource_exhausted` | The Worker's output spool is full, so this run's output could not be saved. | Check the spool volume's free space and the Worker's spool limits. | operator | no | elitea-worker-rust |
| `agent_output.spool_unavailable` | The Worker could not read or write its output spool, so this run's output waits and is tried again. | Check the spool volume; the Worker retries within the run's lease. | operator | yes | elitea-worker-rust |
| `agent_output.unavailable` | Main's output service did not answer, so this run's output waits and is sent again. | Check Main's runtime listener; the Worker retries within the run's lease. | operator | yes | elitea-worker-rust |

### agent_progress

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `agent_progress.invalid_configuration` | The Worker's progress publication settings are invalid, so this run's progress updates are not sent. | Check the Worker's output session limit, then restart the Worker. | operator | no | elitea-worker-rust |
| `agent_progress.invalid_state` | A progress update did not match this run's state, so it was not sent. | Report the support reference to the platform team. | operator | no | elitea-worker-rust |
| `agent_progress.output_rejected` | Main refused this run's progress update, so the turn will be recovered from its last checkpoint. | Read the cause; if Main keeps refusing updates for new runs, check the Worker and Main versions. | operator | no | elitea-worker-rust |
| `agent_progress.output_unavailable` | Main's output service did not answer a progress update, so the update is kept and sent again. | Check Main's runtime listener; the Worker reconnects on its own. | operator | yes | elitea-worker-rust |

### api

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `api.authentication_required` | Authentication is required to access this resource. | Sign in or provide a valid credential and try again. | user | no | elitea-main |
| `api.forbidden` | You do not have permission to perform this action. | Ask a project or platform administrator to grant the required permission. | user | no | elitea-main |
| `api.gateway_timeout` | The request timed out while waiting for the backend operation. | Try again; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `api.invalid_request` | The request is invalid or malformed. | Check the request path, query parameters, headers, and JSON body, then try again. | user | no | elitea-main |
| `api.not_found` | The requested resource was not found. | Check the identifier and project, then try again. | user | no | elitea-main |

### audit

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `audit.activity_source_absent` | This deployment has no gateway request log, so there are no model calls to summarise. | Apply the shared database migrations (the request log is shared migration 0099), then reload. | operator | no | elitea-main |
| `audit.activity_user_invalid` | The activity summary needs one user, named by a positive whole number. | Open the summary from the user's row on the Users page. | user | no | elitea-main |
| `audit.activity_user_not_found` | No account exists for this user, so there is no activity summary to show. | Reload the Users page; the account was deleted or erased. | user | no | elitea-main |
| `audit.activity_window_invalid` | The activity summary needs a window with both dates that spans at most 90 days. | Choose a shorter range in the drawer, then try again. | user | no | elitea-main |
| `audit.cursor_invalid` | The Audit Trail page cursor is not one this list gave out, or does not fit the requested sort. | Go back to the first page of the Audit Trail and page from there. | user | no | elitea-main |
| `audit.event_type_unknown` | The Audit Trail event type filter names a type the Audit Trail does not have. | Choose an event type from the Audit Trail type list, or clear the filter. | user | no | elitea-main |
| `audit.via_unknown` | The Audit Trail filter for agent work has a value the Audit Trail does not have. | Send mcp, assistant or any_agent, or clear the filter. | user | no | elitea-main |

### auth

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `auth.fresh_sign_in_unavailable` | A fresh sign-in is not available on this deployment. | Ask an administrator to check that single sign-on or the Form sign-in is set up on this deployment and that the Form sign-in is not refused for administration. | both | no | elitea-main |
| `auth.mcp_token_not_accepted` | A token of an MCP client opens only the endpoint it was issued for, so the request was refused. | Use the admin MCP endpoint with that client, or create a personal access token for the API. | both | no | elitea-main |
| `auth.saml_missing_cookie` | The assertion request has a missing or invalid login request cookie. | Restart single sign-on from the login page. | user | no | elitea-main |
| `auth.saml_missing_response` | The assertion request is missing SAMLResponse. | Restart single sign-on from the identity provider. | user | no | elitea-main |
| `auth.session_create_failed` | The browser session could not be created. | Try signing in again; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `auth.sso_unavailable` | Single sign-on is not available right now. | Check identity provider configuration and database health, then try again. | both | yes | elitea-main |
| `auth.too_many_attempts` | Too many sign-in attempts were made from this client. | Wait for the retry window to elapse before signing in again. | user | yes | elitea-main |
| `auth.user_provisioning_failed` | User provisioning failed during single sign-on. | Report the support reference to an administrator to check identity provider attributes and account status. | both | no | elitea-main |

### backup

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `backup.archive_limits_exceeded` | The backup is larger or has more parts than the platform allows to read, so nothing was written. | Make a smaller backup with fewer parts, then restore it. | user | no | elitea-main |
| `backup.archive_unreadable` | The file is not a project backup that this platform can read. | Upload a file that this platform made, without changes. | user | no | elitea-main |
| `backup.archive_unsupported_version` | The backup was made in a format that this platform does not support. | Use a platform of the same or a newer version to restore it. | user | no | elitea-main |
| `backup.audit_unavailable` | The action could not be recorded in the audit trail, so it was refused. | Try again later. If it repeats, tell the platform team. | both | yes | elitea-main |
| `backup.busy` | The server is reading other archives right now, so this one was not opened. | Wait a moment, then try again. | user | yes | elitea-main |
| `backup.category_unavailable` | A part of the backup that was asked for is not available, so nothing was started. | Open the backup options, untick the part that is not available, then try again. | user | no | elitea-main |
| `backup.failed` | The backup stopped with an error, and nothing was kept. | Try again. If it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `backup.in_progress` | Another backup or restore of this project is running, so a new one did not start. | Wait for it to finish or cancel it, then try again. | user | yes | elitea-main |
| `backup.limit_reached` | This project already keeps the most backups the platform allows, so a new one did not start. | Delete a backup you no longer need, then try again. | user | no | elitea-main |
| `backup.members_not_allowed` | You may not restore members, or give a role that is higher than your own. | Ask a project administrator, or leave members out. | user | no | elitea-main |
| `backup.no_longer_allowed` | The person who asked for this job no longer has the right to do it, so it was stopped. | Ask someone who holds the right to start it again. | user | no | elitea-main |
| `backup.not_found` | There is no such backup in this project. | Open the list of backups and pick one that exists. | user | no | elitea-main |
| `backup.not_ready` | The backup is not ready or has expired. | Wait for the backup to finish, or make a new one. | user | yes | elitea-main |
| `backup.passphrase_required` | This archive needs a passphrase, and none was given. | Enter the passphrase of the archive, then try again. | user | no | elitea-main |
| `backup.passphrase_too_weak` | The passphrase is too short to protect the archive, so nothing was started. | Use a longer passphrase. A lost passphrase cannot be recovered. | user | no | elitea-main |
| `backup.passphrase_wrong` | The passphrase does not open this archive. | Check the passphrase and try again. | user | yes | elitea-main |
| `backup.preview_not_found` | The restore preview does not exist or has expired, so nothing was restored. | Upload the file again to make a new preview. | user | no | elitea-main |
| `backup.project_create_not_allowed` | The person is not allowed to create a project, so the restore into a new project did not start. | Restore into an existing project, or ask an administrator to create one. | user | no | elitea-main |
| `backup.project_suspended` | The project is suspended, so nothing can be restored into it. | Ask a platform administrator to lift the suspension, then try again. | user | no | elitea-main |
| `backup.restore_failed` | The restore stopped with an error and wrote nothing. | Try again. If it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `backup.restore_incomplete` | The restore wrote the objects, but some parts of it did not finish. | Read the list of parts that failed in the result, fix the cause, and add them by hand or restore again into this project. | user | no | elitea-main |
| `backup.restore_too_late` | The restore has written its definitions, so it cannot be stopped. | Wait for the restore to finish. | user | no | elitea-main |
| `backup.running` | The backup is running, so it cannot be deleted. | Cancel the backup first, then delete it. | user | no | elitea-main |
| `backup.scan_failed` | The text of the project could not be checked for secrets, so the backup stopped and nothing was kept. | Shorten the very long text named in the job, then try again. | both | no | elitea-main |
| `backup.secrets_need_encryption` | This file holds passwords and keys and is not encrypted, so it was not read. | Make a new backup with a passphrase, then use that file. | user | no | elitea-main |
| `backup.secrets_not_allowed` | The platform does not allow backups to hold passwords and keys. | Ask a platform administrator to allow it in the Configuration, or leave passwords and keys out. | user | no | elitea-main |
| `backup.storage_unavailable` | This platform has no storage for backups, so the action was not done. | Ask the platform team to set up the object store. | both | no | elitea-main |
| `backup.too_many_attempts` | Too many tries to open an encrypted archive were made in a short time. | Wait a few minutes, then try again. | user | yes | elitea-main |

### browsersession

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `browsersession.authorization_unavailable` | Browser session authorization is temporarily unavailable. | Check PostgreSQL and permission resolution health, then try again. | both | yes | elitea-main |
| `browsersession.ended` | This browser session has already ended. | Start a new run if you need a live browser view. | user | no | elitea-main |
| `browsersession.lookup_unavailable` | The browser session store is temporarily unavailable. | Check PostgreSQL connectivity and try again. | both | yes | elitea-main |
| `browsersession.not_found` | The browser session was not found. | Check the session identifier and confirm the run is still active. | user | no | elitea-main |
| `browsersession.origin_not_allowed` | The request origin is not allowed to view this browser session. | Open the browser view from an allowed platform origin. | user | no | elitea-main |
| `browsersession.supervisor_busy` | The browser supervisor is busy and cannot open another view right now. | Wait a few seconds and try again. | both | yes | elitea-main |
| `browsersession.too_many_views` | Too many browser session views are currently open for this user. | Close an existing browser view and wait before retrying. | user | yes | elitea-main |
| `browsersession.unavailable` | The browser session supervisor could not be reached or refused the view. | Check the browser supervisor service and Main logs using the support reference. | both | yes | elitea-main |
| `browsersession.websocket_required` | A browser session view requires a WebSocket upgrade request. | Connect using a WebSocket client. | user | no | elitea-main |

### code

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `code.registration_contended` | A Code visit or intent registration kept conflicting with concurrent registrations of the same run after its bounded retries, so Main answered it as retryable. | Nothing when it is rare; the Worker tries again. If one run repeats it, report the support reference. | operator | yes | elitea-main |
| `code.registration_failed` | Main could not complete a Code visit or intent registration because a dependency failed, so it answered it as retryable. | Read stage and cause; check Main's database if it repeats. The Worker tries the same registration again. | operator | yes | elitea-main |
| `code.registration_refused` | Main refused a Code visit or intent registration: a claim, permission, source, configuration, input or record check failed closed. | Read stage: claim means the Worker's claim, lease or the actor's permission; the others mean the Worker's request did not match the run's frozen pipeline. Report the support reference if the run was healthy. | operator | no | elitea-main |

### credential_governance

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `credential_governance.acknowledgement_required` | Enforce would refuse runs that Audit only recorded, and the count was not acknowledged, so the change was not recorded. | Send the would-deny count shown in the preflight with the change. | user | no | elitea-main |
| `credential_governance.change_expired` | The mode change waited longer than 24 hours, so it expired. | Propose the change again. | user | no | elitea-main |
| `credential_governance.change_not_found` | No such credential governance mode change exists, so nothing was changed. | Read the history for the change ids. | user | no | elitea-main |
| `credential_governance.change_not_pending` | The mode change is no longer waiting, so it was not changed. | Read the history for how it ended. | user | no | elitea-main |
| `credential_governance.change_pending` | Another credential governance mode change is already waiting for its second person, so this one was not recorded. | Confirm, decline or cancel the waiting change first. | user | no | elitea-main |
| `credential_governance.mode_locked` | The deployment locks the credential governance mode, so it cannot be changed here. | Change the mode through the deployment configuration and restart. | both | no | elitea-main |
| `credential_governance.mode_unchanged` | The credential governance mode is already the one asked for, so nothing was changed. | Pick a different target mode. | user | no | elitea-main |
| `credential_governance.note_invalid` | The change note is shorter than 10 or longer than 1000 characters, so the change was not recorded. | Write a note of 10 to 1000 characters that says why the mode changes. | user | no | elitea-main |
| `credential_governance.preflight_blocked` | A preflight check blocks this change, so the mode was not changed. | Fix the failing check shown in the preflight and propose the change again. | both | no | elitea-main |
| `credential_governance.preflight_changed` | The preflight result changed after the change was proposed, so it was not applied. | Read the preflight again and propose the change again. | user | no | elitea-main |
| `credential_governance.proposer_only` | Only the person who proposed a mode change can cancel it, so it was refused. | Ask the proposer to cancel it, or decline it as a second person. | user | no | elitea-main |
| `credential_governance.same_person` | A mode change needs a second person, and the caller is the one who proposed it, so it was refused. | Ask another person with the approve permission to decide it. | user | no | elitea-main |
| `credential_governance.target_invalid` | The target mode is not one of off, audit_only or enforce, so the request was refused. | Use one of the three modes. | user | no | elitea-main |

### delegation

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `delegation.second_approver_required` | This delegation grant needs a second approver and the caller proposed it, so it was not approved. | Ask another person who can approve agents in the project to approve it. | user | no | elitea-main |

### dependency

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `dependency.database_unavailable` | Main lost its database; requests that need it fail and Workers get retryable answers until it is back. | Check PostgreSQL and PgBouncer; Main resumes on its own when the database answers again. | operator | yes | elitea-main |
| `dependency.nats_unavailable` | Main lost NATS; admitted runs wait in the outbox and claimed runs continue. | Check the NATS server; Main reconnects on its own. | operator | yes | elitea-main |

### discovery

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `discovery.floor_unsupported` | The worker of this run cannot ask before the calls of an agent or pipeline that Auto-discovery starts, so nothing was started. | Send the message again; if it happens again, an administrator checks that every runtime worker runs the version of Main. | both | yes | elitea-main |

### evaluation

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `evaluation.agent_not_in_project` | The evaluation run names an agent that is not in this project. | Pick an agent of this project, then start the run again. | user | no | elitea-main |
| `evaluation.code_data_too_large` | The case's input, output and expected output are too large to hand to validation code. | Shorten the case, or score the dimension with the AI or human engine. | user | no | elitea-main |
| `evaluation.code_execution_failed` | The code sandbox could not run the dimension's validation code for this case. | Run the evaluation again; if it repeats, ask an administrator to check the code sandbox. | both | yes | elitea-main |
| `evaluation.code_raised` | The dimension's validation code raised an error for this case. | Read the error shown with the result, fix the validation code in the library, and run the evaluation again. | user | no | elitea-main |
| `evaluation.code_result_invalid` | The dimension's validation code set a result that is not a number or a boolean, or is not a finite number. | Set result to a number or a boolean in the validation code, then run the evaluation again. | user | no | elitea-main |
| `evaluation.code_result_missing` | The dimension's validation code finished without setting result. | Set the variable result in the validation code, then run the evaluation again. | user | no | elitea-main |
| `evaluation.code_result_out_of_scale` | The dimension's validation code set a result outside the dimension's scale. | Keep result between the scale's minimum and maximum, or change the scale, then run the evaluation again. | user | no | elitea-main |
| `evaluation.code_sandbox_unavailable` | This deployment has no code sandbox, so a dimension scored by code cannot be scored. | Ask an administrator to enable the code sandbox, or score the dimension with the AI or human engine. | both | no | elitea-main |
| `evaluation.code_timeout` | The dimension's validation code did not finish within its time limit for this case. | Make the validation code faster or simpler, then run the evaluation again. | user | yes | elitea-main |
| `evaluation.cost_calls_missing` | The run recorded model calls that the gateway request log does not hold, so the cost of the evaluation run is unknown. | Check the request log of the LLM gateway: it dropped calls while the run was going. | both | no | elitea-main |
| `evaluation.cost_ledger_unavailable` | This database has no usage ledger, so the evaluation run's billed cost cannot be read. | Run the shared database migrations of the platform. | both | no | elitea-main |
| `evaluation.cost_rows_missing` | At least one model call of the evaluation run was still not in the usage ledger 15 minutes after the run ended, so its cost is unknown. | Check the usage write-back of the LLM gateway and the scheduler; the cost settles if the missing rows arrive later. | both | yes | elitea-main |
| `evaluation.cost_settled` | Every model call of the evaluation run is billed, so the cost is the billed cost. | Nothing to do. | both | n/a | elitea-main |
| `evaluation.cost_settling` | The evaluation run's billed cost is not final yet: the run has not finished, or some of its model calls are not billed yet. | Wait: the page reads the cost again until it is settled. | both | yes | elitea-main |
| `evaluation.cost_unknown` | The evaluation run's billed cost cannot be determined. | Read the reason next to it; the estimated cost is still shown. | both | n/a | elitea-main |
| `evaluation.cost_unpriced` | At least one model call of the evaluation run has no price or no reported token count, so its cost is unknown. | Ask an administrator to set the model's price in the model catalogue; a later run then has a cost. | both | no | elitea-main |
| `evaluation.path_rows_mixed` | The evaluation run selects the combined Expected path dimension together with one of its three groups. | Select either Expected path, or Required tool calls, Forbidden tools and Tool call budget, then start the run again. | user | no | elitea-main |
| `evaluation.schedule.actor_refused` | The scheduled evaluation did not start because the user who saved the schedule may not start evaluation runs in the project. | Ask a user who may start evaluation runs to save the gate suite again. | operator | yes | elitea-main |
| `evaluation.schedule.budget_exhausted` | The scheduled evaluation did not start because the project's budget is used up. | Raise the project's budget or wait for it to reset; the scheduler tries again after one day. | operator | yes | elitea-main |
| `evaluation.schedule.changed` | The scheduler evaluated the agent because its default version changed after its last score. | No action is needed. | operator | n/a | elitea-main |
| `evaluation.schedule.interrupted` | The scheduled evaluation did not start because the process stopped while it started the runs. | No action is needed; the scheduler tries again after one day. | operator | yes | elitea-main |
| `evaluation.schedule.new` | The scheduler evaluated the agent because its default version had no scheduled score. | No action is needed. | operator | n/a | elitea-main |
| `evaluation.schedule.not_runnable` | The scheduled evaluation did not start because no scheduled suite of the agent can run. | Check that the suite's dataset has an active case and that its dimensions can be scored. | operator | yes | elitea-main |
| `evaluation.schedule.stale` | The scheduler evaluated the agent because its last score was older than the period of its suite. | No action is needed. | operator | n/a | elitea-main |
| `evaluation.schedule.start_failed` | The scheduled evaluation did not start because of an unexpected error. | Read the log of the main service; the scheduler tries again after one day. | operator | yes | elitea-main |
| `evaluation.verdict_failed` | The evaluation run's overall score is below 50. | Read the results with a low score, then change the agent and run the evaluation again. | user | n/a | elitea-main |
| `evaluation.verdict_none` | The evaluation run has no verdict: it has not finished, or nothing was scored. | Wait for the run to finish, or read the results to see why there is no score. | user | n/a | elitea-main |
| `evaluation.verdict_passed` | The evaluation run is complete, its score is 50 or more, and no result missed its target. | Nothing to do. | user | n/a | elitea-main |
| `evaluation.verdict_reason_cases_errored` | At least one case has a result with an error, so it was not fully scored. | Read the reason on the results that were not scored. | user | n/a | elitea-main |
| `evaluation.verdict_reason_cases_unscored` | At least one case has a result that is missing, skipped or waiting for a person. | Record the human scores that are waiting, or run the evaluation again. | user | n/a | elitea-main |
| `evaluation.verdict_reason_limit_reached` | The run reached its token or cost limit before every case was scored. | Raise the run limit, or use fewer cases. | user | n/a | elitea-main |
| `evaluation.verdict_reason_no_score` | Nothing in the run was scored. | Read the results to see why there is no score. | user | n/a | elitea-main |
| `evaluation.verdict_reason_no_targets` | No dimension of the run has a target, so the verdict is based on the score alone. | Set a target on the dimensions to check them. | user | n/a | elitea-main |
| `evaluation.verdict_reason_not_finished` | The run has not finished. | Wait for the run to finish. | user | n/a | elitea-main |
| `evaluation.verdict_reason_run_failed` | The run ended with an error. | Read the error on the run, correct the cause and run the evaluation again. | user | n/a | elitea-main |
| `evaluation.verdict_reason_run_stopped` | The run was stopped before it finished. | Run the evaluation again to get a full verdict. | user | n/a | elitea-main |
| `evaluation.verdict_reason_score_low` | The overall score is below 50. | Read the results with a low score. | user | n/a | elitea-main |
| `evaluation.verdict_reason_targets_missed` | At least one dimension missed its target. | Read the results that say Missed. | user | n/a | elitea-main |
| `evaluation.verdict_warning` | The evaluation run's score is not below 50, but a target was missed or some of the evidence is missing. | Read the reasons next to it, then the results that missed a target or have no score. | user | n/a | elitea-main |
| `evaluation.version_not_of_agent` | The evaluation run names a version that does not belong to the agent it names. | Pick a version of that agent, then start the run again. | user | no | elitea-main |

### events

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `events.source_unavailable` | The project event source is temporarily unavailable. | Check NATS connectivity and Main logs using the support reference. | both | yes | elitea-main |
| `events.stream_unsupported` | The response writer does not support server-sent event streaming. | Check that no buffering proxy or middleware strips streaming support. | operator | no | elitea-main |

### execution

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `execution.cancel_failed` | Main could not stop the agent execution. | Check whether the execution is still running and try again; if it persists, report the support reference. | both | yes | elitea-main |
| `execution.cancel_not_allowed` | Message is not active or cannot be stopped by this user. | Refresh the conversation to confirm the run's current status. | user | no | elitea-main |
| `execution.capacity_busy` | The service is busy processing other requests, so the execution could not be admitted. | Wait a few seconds and try again. | user | yes | elitea-main |
| `execution.idempotency_conflict` | The agent execution request conflicts with an existing turn. | Use a new request identifier for a new turn or retry with the original payload. | user | no | elitea-main |
| `execution.launch_failed` | Main could not launch the agent execution. | Read the cause and support reference; if the request was valid, check Main's database and admission dependencies. | both | n/a | elitea-main |
| `execution.node_recovery_unavailable` | Node recovery is unavailable for this request. | Refresh the conversation and check whether the failed node can still be recovered. | user | n/a | elitea-main |
| `execution.pause_failed` | Main could not record or settle a pause on the agent execution. | Read the cause and support reference, and check Main's database and credential delegation store. | operator | yes | elitea-main |
| `execution.resume_failed` | Main could not resume or continue the paused agent execution. | Refresh the conversation state and try again; if it repeats, report the support reference. | both | n/a | elitea-main |
| `execution.task_expansion_unsupported` | Task meta and task result are not served on this transport; read the response message items. | Remove the meta and result query parameters and read the response message items instead. | user | no | elitea-main |
| `execution.task_not_found` | Task not found. | Check the task identifier and project, then try again. | user | no | elitea-main |
| `execution.task_status_unavailable` | Main could not read the agent task status. | Try again; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |

### graph

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `graph.execution_failed` | Pipeline graph execution stopped with a node or runtime error. | Read the node error lines for this support reference to see which node stopped the graph. | operator | no | elitea-worker-rust |
| `graph.fanout.agent_tool_pipeline_unsupported` | A Map item or Parallel branch runs a saved Agent whose saved pipeline tool holds a Code or Agent node, or is reached through another Agent, so the pipeline was refused before it started. | Nothing on the platform; the author removes that node from the pipeline tool, or attaches the pipeline to the Agent directly. | operator | no | elitea-worker-rust |
| `graph.fanout.child_failed` | A Map item or Parallel branch failed; this line names its own code, its fixed sentence and a safe cause chain, so the fan-out failure can be traced to one item. | Find the item by item and item_ref (the support_ref of its failed join entry); member_code and cause say why it failed. | operator | n/a | elitea-worker-rust |
| `graph.fanout.code_below_root` | A Map or Parallel whose worker or branch is a Code node sits inside a saved child pipeline, so the pipeline was refused before it started: fan-out Code runs only in the started pipeline for now. | Nothing on the platform; the author moves the Map or Parallel into the started pipeline, or runs the Code inside a child pipeline without a fan-out. | operator | no | elitea-worker-rust |
| `graph.fanout.deadline_insufficient` | A fan-out node with Code items was refused before it started because its items cannot finish before the run's deadline. | Nothing on the platform; the user lowers the item count or raises the node's concurrency, or the run is given more time. | operator | no | elitea-worker-rust |
| `graph.recursion_limit` | Pipeline execution stopped because it reached the graph recursion limit. | Check the pipeline graph for unbounded loops or excessive cycles before running again. | both | no | elitea-worker-rust |

### httpaction

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `httpaction.dispatch_failed` | An HTTP action dispatch or durability step failed with an uncertain or unavailable outcome. | Check the target service, database, and artifact storage; reconcile non-retryable effects before re-running. | operator | n/a | elitea-main |
| `httpaction.egress_denied` | An HTTP action request was refused by Main's outbound egress policy. | Check the target host against the HTTP action egress allowlist and ensure no private or loopback destination is used. | both | no | elitea-main |
| `httpaction.policy_denied` | Main refused an HTTP action because the guardrail policy, credential, or retry rule denied it. | Check the agent's toolkit policy, the action rule configuration, and the referenced credential permissions. | both | no | elitea-main |
| `httpaction.request_invalid` | An HTTP action invocation failed request validation or response projection. | Check the HTTP action rule template, inputs, and expected response contract. | both | no | elitea-main |
| `httpaction.response_limit_exceeded` | An HTTP action response exceeded the configured byte limit or could not be stored as an artifact. | Raise the rule's response limit or configure an output artifact bucket for large payloads. | both | no | elitea-main |

### index

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `index.data_tool_not_selected` | The toolkit's Index data tool is turned off, so the index cannot be built. | Select the Index data tool in the toolkit's configuration, save it, then start the index again. | user | no | elitea-main |
| `index.scheduling_disabled` | Scheduled indexing is switched off on this deployment, so the schedule cannot be turned on. | Reindex by hand, or ask an operator to turn index scheduling on (it needs index ingest dispatch, and ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED must not be false). | both | no | elitea-main |

### internal

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `internal.panic` | A component crashed on an unexpected condition; the request or task it was handling failed. | Report the support reference to the platform team; the log line holds the bounded stack. | both | n/a | all |
| `internal.unexpected` | An unexpected error stopped this request. | Try again; if it repeats, report the support reference to the platform team. | both | n/a | all |

### inventory

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `inventory.not_enabled` | Inventory is not enabled in this deployment. | Ask an administrator to configure the Inventory service if it is needed. | user | no | elitea-main |
| `inventory.refresh_actor_lost_access` | The person whose access runs this source's automatic refresh can no longer use it. | Ask a project administrator to restore that person's access, or turn the automatic refresh off for this source. | both | no | elitea-main |
| `inventory.refresh_branch_unavailable` | GitHub did not give the head of this source's branch. | Check that the branch exists and that the source's credential can read the repository. | both | no | elitea-main |
| `inventory.refresh_confirmation_required` | The refresh would read more than the confirmation threshold allows, so it was recorded and not run. | Narrow the source's patterns, or run the ingestion by hand and confirm it. | both | no | elitea-main |
| `inventory.refresh_credential_unavailable` | The credential of this source's toolkit cannot be used for the automatic refresh. | Share the credential with the person who switched the automatic refresh on, or choose another one in the source toolkit. | both | no | elitea-main |
| `inventory.refresh_host_not_allowed` | This deployment may not read from the repository host of this source, so refresh does not run. | Ask an operator to add the host to the Inventory git allowlist, or use another source. | both | no | elitea-main |
| `inventory.refresh_not_confirmed` | No person has confirmed automatic refresh for this source since it last changed, so it does not run. | Switch automatic refresh on again for the source and save the toolkit. | both | no | elitea-main |
| `inventory.refresh_not_indexed` | This source has no completed run yet, so the automatic refresh waits for the first one. | Run the ingestion once by hand; the refresh follows the branch after that. | both | no | elitea-main |
| `inventory.refresh_run_failed` | The last automatic refresh run ended with an error and was not repeated. | Fix the cause shown by the last run, then run the ingestion by hand. | both | no | elitea-main |
| `inventory.refresh_run_stuck` | A run of this source has held the graph for far longer than a run takes, so no new refresh can start. | Ask an operator to check the Inventory engine, then run the ingestion by hand. | both | no | elitea-main |
| `inventory.refresh_source_changed` | The source toolkit changed where it reads from after automatic refresh was switched on, so refresh stopped. | Check the source toolkit, then switch automatic refresh off and on again to confirm it. | both | no | elitea-main |
| `inventory.refresh_source_missing` | The source toolkit of this source is gone or is not visible to the person who switched refresh on, so there is no branch to follow. | Remove the source from the Inventory toolkit, or choose a source toolkit that exists. | both | no | elitea-main |
| `inventory.refresh_source_unsupported` | The automatic refresh follows GitHub repositories only, and this source is another kind. | Run the ingestion by hand, or turn the automatic refresh off for this source. | both | no | elitea-main |
| `inventory.source_not_configured` | This Inventory Search toolkit has no Inventory toolkit chosen, so it has no index to read and no answer from it means anything. | Open the toolkit and set its Inventory Toolkit field (inventory_toolkit) to an Inventory toolkit that has been ingested. | both | no | elitea-main |
| `inventory.source_unavailable` | The Inventory toolkit chosen on this Inventory Search toolkit does not exist or you cannot read it. | Open the toolkit and set its Inventory Toolkit field (inventory_toolkit) to an Inventory toolkit you can read. | both | no | elitea-main |

### llmproxy

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `llmproxy.audio_limit_exceeded` | Main stopped an audio model request at the edge because it exceeded size, concurrency, or deadline bounds. | Reduce the audio payload size or concurrent audio requests and try again. | both | no | elitea-main |
| `llmproxy.gateway_unavailable` | Main could not reach the LLM gateway for this model request. | Check the LLM gateway service health, mTLS certificates, and support reference in both Main and gateway logs. | operator | yes | elitea-main |
| `llmproxy.realtime_accept_failed` | Main failed to upgrade the realtime WebSocket connection after the LLM gateway accepted it. | Check ingress WebSocket headers and support_ref in Main logs. | operator | yes | elitea-main |
| `llmproxy.stream_broken` | The LLM gateway response stream ended unexpectedly before completion. | Search Main and LLM gateway logs by support_ref to inspect the interrupted model call. | operator | yes | elitea-main |

### mcp

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `mcp.authentication_unavailable` | Authentication lookup is temporarily unavailable for this MCP request. | Check Main's database and try again. | both | yes | elitea-main |
| `mcp.resume_cursor_unavailable` | The MCP resume cursor is expired, invalid, or not available to this caller. | Start a fresh MCP tool call instead of resuming the expired stream. | user | no | elitea-main |
| `mcp.resume_lookup_unavailable` | The MCP tool catalog could not be read while resuming the stream. | Try reconnecting shortly; if it repeats, check Main's database. | both | yes | elitea-main |
| `mcp.sse_required` | Resuming an MCP tool stream requires an event-stream Accept header. | Send Accept for event-stream when reconnecting with a resume cursor. | user | no | elitea-main |
| `mcp.toolkit_observation_unavailable` | Toolkit run observation is not available on this server. | Retry later or start a fresh MCP tool call. | both | yes | elitea-main |

### model_gateway

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `model_gateway.provider_quota_refused` | The model provider refused the request because of its own quota or billing. | Ask an administrator to check the quota and billing of the provider account. | user | no | elitea-worker-rust |

### monitoring

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `monitoring.agent_not_found` | The agent is not an agent of this project. | Choose an agent of this project. | user | no | elitea-main |
| `monitoring.analysis_attempts_exhausted` | Too many analyses failed today, so no more are tried until tomorrow. | Try again tomorrow, or ask a platform administrator to check the project's model. | user | no | elitea-main |
| `monitoring.analysis_budget_exhausted` | The budget of the project is used up, so the model was not called. | Ask the project owner to raise the budget, then try again. | user | no | elitea-main |
| `monitoring.analysis_cap_reached` | The project has reached the number of analyses of chat history it may ask for today. | Try again tomorrow, or ask a platform administrator to raise the limit. | user | no | elitea-main |
| `monitoring.analysis_failed` | The model gave no answer that the platform can use, so there is no analysis. | Try again in a moment. | user | yes | elitea-main |
| `monitoring.analysis_no_run` | The agent has no recent run on chat history with judged turns to analyse. | Run the monitoring of the agent in History or Hybrid mode, then analyse it. | user | no | elitea-main |
| `monitoring.analysis_run_not_latest` | Only the latest run on chat history of the agent can be analysed, and this is not it. | Open the latest run of the agent and analyse that one. | user | no | elitea-main |
| `monitoring.analysis_version_changed` | The instructions of the agent version changed after this run, so the run no longer says anything about them. | Run the monitoring of the agent again, then analyse the new run. | user | no | elitea-main |
| `monitoring.analysis_version_forbidden` | You may not read this agent version, so you cannot analyse it. | Ask a project admin who may read the version. | user | no | elitea-main |
| `monitoring.analysis_version_gone` | The agent version that this run judged no longer exists. | Run the monitoring of the agent again, then analyse the new run. | user | no | elitea-main |
| `monitoring.cap_reached` | The project already watches the most agents it may watch. | Stop watching another agent first. | user | no | elitea-main |
| `monitoring.caps_invalid` | A sampling cap for chat history is missing or outside its hard bounds, so no chat turn was read. | Correct the monitoring caps in the platform settings. | operator | no | elitea-main |
| `monitoring.consent_missing` | The project has not agreed that agent answers are scored from chat history, so no chat turn was read. | Ask a project administrator to grant the consent first. | both | no | elitea-main |
| `monitoring.disabled_by_platform` | The platform setting for scoring chat history is off, so the project cannot agree to it. | Ask a platform administrator to turn the setting on. | both | no | elitea-main |
| `monitoring.history_too_thin` | The agent has too few eligible chat turns after the sampling caps, so it was not scored from chat history. | Wait until more chats with the current version exist. | both | yes | elitea-main |
| `monitoring.judge_unparseable` | The judge model answered in a form that the platform cannot read, so the turn has no score. | No action is needed; the next run judges the turn again. | both | n/a | elitea-main |
| `monitoring.platform_disabled` | The platform setting for scoring chat history is off, so no chat turn was read. | Ask a platform administrator to turn the setting on. | both | no | elitea-main |
| `monitoring.run_in_progress` | This agent already has a monitoring run in progress. | Wait for the run to finish, then start another. | user | yes | elitea-main |
| `monitoring.run_too_soon` | This agent was run less than five minutes ago. | Wait a few minutes, then run it again. | user | yes | elitea-main |
| `monitoring.session_required` | Only a signed-in browser session can change the consent for scoring chat history. | Sign in to the web app as a project administrator and change it there. | user | no | elitea-main |
| `monitoring.turn_unmaskable` | The platform could not mask a chat turn with certainty, so it left the turn out of the sample. | No action is needed. | operator | n/a | elitea-main |

### native_auth

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `native_auth.agent_client_permission` | Only a global administrator can register, enable or change an MCP client. | Ask a global administrator to make the change. Switching the client off or deleting it needs no more than this page does. | both | no | elitea-main |
| `native_auth.browser_session_refused` | This browser session cannot approve an MCP client. | Sign in with single sign-on or with a login and password, then connect the client again. | both | no | elitea-main |
| `native_auth.client_kind_fixed` | The kind of a registered client cannot change. | Delete the client and register it again with the other kind. | both | no | elitea-main |
| `native_auth.default_project_unavailable` | The project this sign-in bills model calls to is no longer available to you. | Connect the client again and choose a project you belong to. | both | no | elitea-main |
| `native_auth.form_session_refused` | A sign-in with a login and password cannot approve an MCP client on this deployment. | Sign in with single sign-on, then connect the client again. | both | no | elitea-main |
| `native_auth.insufficient_scope` | This sign-in does not hold the scope that this request needs. | Connect the client again and allow the scope named in the WWW-Authenticate header. | both | no | elitea-main |
| `native_auth.invalid_target` | The sign-in names a resource that is missing, unknown or not the one that was approved. | Connect the client again with the address this deployment publishes. | both | no | elitea-main |
| `native_auth.mcp_sign_in_unavailable` | This server is not set up to sign in an MCP client. | Report it to the platform team with the time of the attempt. | both | no | elitea-main |
| `native_auth.metadata_document_refused` | The metadata document of this client could not be read or does not match its registration. | Check the document address and the redirect addresses of the registered client. | both | no | elitea-main |
| `native_auth.recent_sign_in_required` | To approve an MCP client you must have signed in recently. | Sign in again and return to the page. | both | no | elitea-main |
| `native_auth.redirect_host_refused` | This client may not use the host localhost as its return address. | Use the loopback address 127.0.0.1 or [::1], or ask an administrator to allow localhost for this client's entry in the client registry file. | both | no | elitea-main |
| `native_auth.redirect_not_registered` | The app's return address is not registered with this server. | Register the exact return address of the client, then connect it again. | both | no | elitea-main |
| `native_auth.registration_disabled` | This deployment does not accept new client registrations, so the client was not registered. | Ask a global administrator to enable a preset for the client, or to allow registration. | both | no | elitea-main |
| `native_auth.registration_invalid` | The registration asks for something this deployment never allows for a client, so it was refused. | Register a public client with a loopback or https redirect and only the coding scopes. | both | no | elitea-main |
| `native_auth.registration_rate_limited` | Too many clients registered from this address lately, so the client was not registered. | Wait an hour and register the client again. | both | yes | elitea-main |
| `native_auth.resource_disabled` | The endpoint this client signs in for is switched off, so no token was issued. | Ask a global administrator to enable it, then connect the client again. | both | no | elitea-main |
| `native_auth.resource_not_allowed` | This deployment does not allow a sign-in for that resource, so no token was issued. | Connect the client to an endpoint this deployment publishes. | both | no | elitea-main |
| `native_auth.scope_refused` | The sign-in asks for a permission that does not exist or that the person does not hold. | Start the sign-in again and choose from the permissions the page offers. | both | no | elitea-main |

### output

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `output.authorization_failed` | Main refused a Worker output stream because its workload session could not be authorized. | Check the Worker workload identity and session state, then inspect Main logs around the run. | operator | no | elitea-main |
| `output.frame_rejected` | Main rejected an execution output frame from a Worker. | Read error_code and cause; retryable rejections heal within the Worker lease, while protocol or binding mismatches require checking Main and Worker versions. | operator | n/a | elitea-main |
| `output.response_missing` | A run ended after its chat answer was deleted or taken by a newer run, so Main settled the run and wrote no message. | No action: a user or the retention sweep deleted the answer, or a newer run took it (answer=superseded), while the run was live. Many with no deletes or retries point to lost chat rows; find the run by support_ref. | operator | n/a | elitea-main |
| `output.runtime_failure_recorded` | A Worker reported a terminal runtime failure for an execution, and Main recorded it. | Read runtime_code and search Worker logs by support_ref to inspect the execution failure. | operator | n/a | elitea-main |

### pipeline

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `pipeline.aggregate.failed` | The Aggregate node could not aggregate this input. | Check the node's source and aggregation settings against the state it reads, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.application_node.failed` | The saved Agent or pipeline node failed during child execution. | Check the child failure line and support reference for the inner node error. | operator | no | elitea-worker-rust |
| `pipeline.code.deadline_insufficient` | A Code attempt was refused before it started because the run's remaining time is shorter than the Code timeout plus the observation margin. | Nothing when the run was near its end; when cause is slot_wait, the Worker was full, so raise code_slots together with the Supervisor's concurrency. | operator | no | elitea-worker-rust |
| `pipeline.code.failed` | The Code node could not complete this execution. | Check the node's code, inputs and limits, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.code.main_retrying` | Main answered a Code visit or intent call with a retryable failure, so the Worker sends the same idempotent call again until the attempt's deadline. | Nothing when it is rare; main_code names Main's registered cause when Main gave one (for example code.registration_contended), otherwise reason says how the call failed. | operator | yes | elitea-worker-rust |
| `pipeline.code.nested_slot` | A Code attempt that already held a Code slot asked for a second one, so it was refused at once instead of waiting for a slot it holds itself. | Report it with the support reference: a code path acquires a Code slot inside another Code attempt, which must not happen. | operator | no | elitea-worker-rust |
| `pipeline.code.slot_waited` | A Code attempt waited more than a second for a slot because this Worker was already running as many Code attempts on that Supervisor as its code_slots allow. | Nothing when it is rare; if it repeats, raise code_slots together with the Supervisor's concurrency. | operator | n/a | elitea-worker-rust |
| `pipeline.code.supervisor_busy` | The sandbox Supervisor answered busy to a Code attempt, so the attempt keeps its slot and retries with backoff until the Supervisor has room. | Nothing when it is rare; if it repeats, more Worker slots share the Supervisor than its concurrency allows, so lower code_slots or raise the concurrency. | operator | yes | elitea-worker-rust |
| `pipeline.code.timeout` | The Code node exceeded its execution timeout. | Increase the node's timeout or optimize the code, then run the pipeline again. | user | yes | elitea-worker-rust |
| `pipeline.code_import_refused` | A Code node on the native Node.js runtime was refused before preparation because its code has a form of import that the runtime does not support. | Nothing on the platform; the message of the run names the import, and the author changes it. | operator | no | elitea-worker-rust |
| `pipeline.code_package_lock_mismatch` | A Code node's dependency preparation was refused because a package it resolves differs from the integrity its author's package lock pins. | Compare the node's package lock with the package the registry or mirror serves; update the lock only if the new content is expected. | operator | no | elitea-worker-rust |
| `pipeline.code_package_not_allowed` | A Code node was refused because it declares or resolves a package outside the platform's Code package allowlist, or one its mirror mode cannot serve; the worker refuses before preparation starts, the preparer before it downloads. | Read the package named on the fault line; add it to the Code packages allowlist if the project may use it. | operator | no | elitea-worker-rust |
| `pipeline.code_package_refused` | A Code node on the native Node.js runtime was refused before preparation because its code names a package without a valid reference, or with two different versions. | Nothing on the platform; the message of the run names the package, and the author changes it. | operator | no | elitea-worker-rust |
| `pipeline.db.egress_refused` | The DB node could not run because database egress or authorization was refused. | Check the database egress allowlist, policy, and credentials for this project. | both | no | elitea-worker-rust |
| `pipeline.db.failed` | The DB node could not complete this database operation. | Check the DB action rule, SQL statements, parameters, and target database state, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.db.marker_table_missing` | The DB node stopped because the target database is missing the idempotency marker table. | Provision the idempotency marker table in the target database, then run the pipeline again. | both | no | elitea-worker-rust |
| `pipeline.db.result_too_large` | The DB node stopped because its query result exceeded the size limit. | Narrow the query filter or row limit, then run the pipeline again. | both | no | elitea-worker-rust |
| `pipeline.db.timeout` | The DB node exceeded its execution timeout. | Increase the node timeout within the 120 second limit or optimize the SQL statements, then run the pipeline again. | user | yes | elitea-worker-rust |
| `pipeline.db.unavailable` | The DB node could not reach its database dependency. | Check target database connectivity and retry the pipeline. | both | yes | elitea-worker-rust |
| `pipeline.definition_invalid` | The pipeline cannot start because its saved definition has an error. | Correct the node or state variable that the message names, then save the pipeline and run it again. | user | no | elitea-main |
| `pipeline.http.egress_denied` | The HTTP Request node was refused by egress or authorization policy. | Check the HTTP egress policy, target host allowlist, and credentials. | both | no | elitea-worker-rust |
| `pipeline.http.failed` | The HTTP Request node could not complete this call. | Check the HTTP action rule, inputs, and target service response, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.http.timeout` | The HTTP Request node exceeded its execution timeout. | Increase the node timeout within the 30 second limit or check the target service response time, then run the pipeline again. | user | yes | elitea-worker-rust |
| `pipeline.http.unavailable` | The HTTP Request node could not reach Main or the target service. | Check Main's HTTP action service and target availability, then retry the pipeline. | both | yes | elitea-worker-rust |
| `pipeline.llm.failed` | The LLM node could not complete this model call. | Check the model configuration and prompt inputs, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.llm.rate_limited` | The model gateway rate limit stopped the LLM node. | Wait briefly or raise the node's retry settings, then run the pipeline again. | user | yes | elitea-worker-rust |
| `pipeline.llm.timeout` | The LLM node exceeded its execution timeout. | Increase the node's timeout or simplify the prompt, then run the pipeline again. | user | yes | elitea-worker-rust |
| `pipeline.llm.unavailable` | The model gateway was unavailable for the LLM node. | Check the model gateway health or retry the pipeline. | user | yes | elitea-worker-rust |
| `pipeline.mcp.failed` | The MCP tool node could not complete this call. | Check the MCP server connection and tool inputs, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.mcp.timeout` | The MCP tool node exceeded its execution timeout. | Increase the node's timeout or check the MCP server response time, then run the pipeline again. | user | yes | elitea-worker-rust |
| `pipeline.node.failed_continued` | A pipeline node failed and its settings recorded the failure in node_errors, so the run went on. | Nothing for the platform; read the node_errors entry with the same support reference to see which node failed. | operator | n/a | elitea-worker-rust |
| `pipeline.node_errors.exhausted` | This run already recorded the most node failures one run may hold, so the next failure stopped the run instead of continuing. | Fix the node that keeps failing, or stop it from looping, then run the pipeline again. | both | no | elitea-worker-rust |
| `pipeline.node_recovery.attempt_failed` | A recoverable pipeline node attempt failed and recorded its recovery decision. | Inspect the node_id, failure_class, and recovery decision; retries or error routes continue automatically when configured. | operator | n/a | elitea-worker-rust |
| `pipeline.node_recovery.child_effect_unknown` | A Code item of a Map or Parallel was interrupted after it may have started and no owner proof showed its effect, so it ended typed and was not run again. | Find the item by its support_ref in the run's failed join entry and check the target system for its effect; the run's other items are unaffected. | operator | no | elitea-worker-rust |
| `pipeline.node_recovery.stopped` | A recoverable pipeline node reached a terminal stop and ended execution. | Read the preceding attempt failure and terminal_code for this support reference before retrying. | operator | no | elitea-worker-rust |
| `pipeline.node_settings.invalid` | A node's settings block in this pipeline is invalid, so the Worker refused to compile the pipeline. | Fix the node's settings in the pipeline editor; the editor and Main name the node and the setting. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_definition_changed` | A checkpoint reclaim found that the saved Agent a root Agent node runs is no longer the definition its stopped step started with, so the run ended typed and the changed Agent did not run. | Nothing to repair on the platform; the saved Agent's version was edited during the run, so the user starts the run again with the current version. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_definition_unproven` | A checkpoint reclaim could not prove which saved Agent version a root Agent node's stopped step started with, so the run ended typed and nothing was repeated. | Nothing to repair on the platform; the step was started by an older Worker or Main gave no definition digest, so the version could not be proven and the user starts the run again. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_receipt_mismatch` | A checkpoint reclaim found a call receipt for a root Agent node that is not this pipeline's own call of its saved Agent, so the run ended typed and nothing was repeated. | Report it with the support reference: the stored receipt names another occurrence, step or Agent, which only a changed or tampered row produces. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_step_foreign_execution` | A checkpoint reclaim found a root Agent node's saved-Agent model checkpoint written by another execution, so the run ended typed and nothing was repeated. | Report it with the support reference: a model scope is derived from its own execution, so another execution's checkpoint there means a changed row. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_step_invalid` | A checkpoint reclaim could not validate the model checkpoint or answer receipt of a root Agent node's saved Agent, so the run ended typed and nothing was repeated. | Report it with the support reference: the Agent's stored step does not belong to this execution, generation and definition, or it cannot be decoded. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_step_may_have_started` | A checkpoint reclaim found that a root Agent node's saved Agent was inside a tool call that may have started, so the run ended typed and the call was not repeated. | Nothing to repair on the platform; the user checks the target system for that call's effect, then starts the run again. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_step_paused` | A checkpoint reclaim found a root Agent node's saved Agent paused for a decision outside a continuation, so the run ended typed and nothing was repeated. | Nothing to repair on the platform; the user answers the card again by starting the run again. | operator | no | elitea-worker-rust |
| `pipeline.recovery.agent_step_session_without_checkpoint` | A checkpoint reclaim found a root Agent node's saved-Agent session with events but no model checkpoint, so the run ended typed and nothing was repeated. | Report it with the support reference: every stored model step writes its checkpoint with it, so its absence means a changed row. | operator | no | elitea-worker-rust |
| `pipeline.recovery.inspect_transient` | A checkpoint reclaim could not read its checkpoint because PostgreSQL was briefly unavailable, so the delivery was kept and is reclaimed again until the run's deadline. | Nothing when it is rare; if it repeats, check PostgreSQL connectivity and lock waits, since suppressed counts the reclaims kept since the last line. | operator | yes | elitea-worker-rust |
| `pipeline.recovery.saved_agent_frontier` | A checkpoint reclaim met a root Agent node running a saved Agent, which cannot resume yet, so the run ended typed and nothing after that node ran. | Nothing to repair on the platform; the user checks what the Agent completed and starts the run again. | operator | no | elitea-worker-rust |
| `pipeline.recovery.tool_pipeline_definition_changed` | A Map item or Parallel branch was interrupted inside a saved pipeline its Agent called, and that pipeline was edited before the run resumed, so the call was not continued and nothing in it ran again. | Nothing to repair on the platform; the user checks what the interrupted call completed and starts the run again on the edited pipeline. | both | no | elitea-worker-rust |
| `pipeline.recovery.tool_pipeline_definition_unproven` | A saved pipeline called by an Agent in a Map item or Parallel branch had no recorded version digest, so it could not be proven unchanged and was not run. | Report the support reference to the platform team; Main did not serve the pipeline's frozen definition digest for this run. | both | no | elitea-worker-rust |
| `pipeline.router.failed` | The Router node could not evaluate its condition on this input. | Check the node's condition and the state it reads, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.saved_code.nested` | A Code node sits in a saved pipeline that another saved pipeline runs, so the pipeline was refused before it started: Code runs only in a saved pipeline the started pipeline runs directly, for now. | Nothing on the platform; the author moves the Code into the saved pipeline the started pipeline runs, or runs that saved pipeline directly from the started pipeline. | operator | no | elitea-worker-rust |
| `pipeline.saved_code.unscoped` | A conversation an older Worker paused continues on the unscoped resolver, where a saved pipeline's Code run as a Map worker or Parallel branch has no owner scope, so the pipeline was refused before it started. | Nothing on the platform; the user starts a new conversation, which runs on the scoped resolver. | operator | no | elitea-worker-rust |
| `pipeline.split_out.failed` | The Split Out node could not split this input. | Check the node's source and split settings against the state it reads, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.state_modifier.failed` | The State Modifier node could not produce its output from this input. | Check the node's template and the state it reads, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.toolkit.failed` | The Toolkit node could not complete this tool call. | Check the toolkit configuration and inputs, then run the pipeline again. | user | no | elitea-worker-rust |
| `pipeline.toolkit.timeout` | The Toolkit node exceeded its execution timeout. | Increase the node's timeout or check the target service, then run the pipeline again. | user | yes | elitea-worker-rust |

### run

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `run.abandoned` | The run stopped reporting and the platform ended it, so its answer may be incomplete. | Send the message again. An operator finds the run by its support reference; a worker log line agent_delivery.terminal_abandoned with the same reference shows why the worker gave up. | both | yes | elitea-main |
| `run.external_wait.actor_not_allowed` | The person who started the run can no longer continue it, so the run did not continue after CI. | Ask a member of the project with access to the conversation to continue it. | user | no | elitea-main |
| `run.external_wait.admission_refused` | The run could not continue after waiting for CI, so its wait was closed. | Start the run again; if it repeats, report the support reference to the platform team. | both | no | elitea-main |
| `run.external_wait.chain_deadline` | The run's unattended deadline came before CI finished, so the wait ended and the run will not continue by itself. | Start the run again, with a longer deadline if CI needs more time. | user | no | elitea-main |
| `run.external_wait.credential_unsupported` | The GitHub toolkit's credential cannot poll without a person present, so the run did not wait. | Give the GitHub toolkit a GitHub App or an access token credential. | both | no | elitea-main |
| `run.external_wait.credential_use_refused` | A governed run's wait needs a credential-use decision for each poll, and the credential broker refused it (or this deployment has none), so the run did not wait or stopped waiting. | Ask an administrator to check the credential grant of the agent for the toolkit's repository, or check CI from the run itself. | both | no | elitea-main |
| `run.external_wait.egress_not_allowed` | The GitHub host of the toolkit is not on the host allowlist of the CI poller, so the run did not wait. | Ask an operator to add the GitHub host to ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST, or leave it empty to allow api.github.com and the toolkit's own GitHub Enterprise host. | both | no | elitea-main |
| `run.external_wait.egress_refused` | The GitHub host is not on the host allowlist the main service may call, so CI could not be checked. | Ask an operator to add the GitHub host to the Code workspace egress allowlist. | operator | no | elitea-main |
| `run.external_wait.external_waits_disabled` | Waiting for CI is turned off for this platform, so the run did not wait. | Ask an administrator to turn on Allow waiting for CI (Agent rules, Approvals), or check CI again later yourself. | user | no | elitea-main |
| `run.external_wait.github_unavailable` | GitHub could not be reached to check CI, so the run did not wait. | Try again later. | user | yes | elitea-main |
| `run.external_wait.invalid_spec` | The wait_for_ci call named no valid pull request or ref, or more check names than allowed, so the run did not wait. | Name one pull request number or one ref, at most 20 check names, and a timeout of at most 2880 minutes. | user | no | elitea-main |
| `run.external_wait.lacks_permission` | The toolkit's credential cannot read checks, commit statuses or pull requests of this repository. | Give the GitHub App the Checks, Commit statuses and Pull requests read permissions, or use a token that can read them. | both | no | elitea-main |
| `run.external_wait.no_required_checks` | No ruleset of the base branch requires a check, so there is nothing for required_only to wait for. | Name the checks to wait for in check_names instead of required_only. | user | no | elitea-main |
| `run.external_wait.not_found` | GitHub could not find the repository, pull request or commit the wait names. | Check the repository, the pull request number or the ref. | user | no | elitea-main |
| `run.external_wait.not_installed` | GitHub refused the toolkit's credential for this repository: the GitHub App is not installed on it or the token is not valid. | Install the GitHub App on the repository, or update the toolkit's token. | both | no | elitea-main |
| `run.external_wait.not_parked` | The run ended before it paused on its wait for CI, so the wait was closed. | Start the run again to wait again. | user | no | elitea-main |
| `run.external_wait.one_wait_per_response` | This answer is already waiting for CI, so a second wait was not started. | Wait for the first wait to end before starting another. | user | no | elitea-main |
| `run.external_wait.poller_unavailable` | No CI poller runs in this deployment, or an operator switched it off, so the run did not wait. | Check CI from the run instead, or ask an operator to switch on runs.external_condition.poll.v1 on Schedules & Tasks. | both | no | elitea-main |
| `run.external_wait.rate_limited` | GitHub's rate limit for the toolkit's credential stopped the first check, so the run did not wait. | Try again after the rate limit resets, or give the toolkit its own GitHub App. | user | yes | elitea-main |
| `run.external_wait.repository_not_allowed` | A governed run can wait only on its GitHub toolkit's saved repository, so this wait was refused. | Wait on the toolkit's saved repository, or use a toolkit saved for the other repository. | user | no | elitea-main |
| `run.external_wait.stopped` | The wait for CI ended because the run was stopped, regenerated or a new message was sent. | Start the run again to wait again. | user | no | elitea-main |
| `run.external_wait.superseded` | The wait for CI ended because a newer message replaced this answer. | Nothing to do; the newer answer continues. | user | no | elitea-main |
| `run.external_wait.surface_unsupported` | Only a chat run in the cloud can wait for CI; a pipeline node or a desktop local turn cannot, so the run did not wait. | Check CI from the run instead, or run the agent in a cloud chat. | user | no | elitea-main |
| `run.external_wait.suspended` | An emergency stop or a suspension covers this run, so its wait for CI ended and the run will not continue by itself. | Start the run again after the suspension is lifted. | both | no | elitea-main |
| `run.external_wait.too_many_waits` | This project already has as many runs waiting for CI as the administrator allows, so this run did not wait. | Let a waiting run finish or stop one, or ask an administrator to raise Waits per project (Agent rules, Approvals, Waiting for CI). | user | yes | elitea-main |
| `run.external_wait.toolkit_unsupported` | The toolkit named by the wait is not a GitHub toolkit this run can use, so the run did not wait. | Call wait_for_ci from a GitHub toolkit of the project. | user | no | elitea-main |

### runner

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `runner.cycle_failed` | A background runner failed its pass and will try again. | Read the cause; while a dependency outage is already reported, these lines are at DEBUG. | operator | yes | elitea-main |
| `runner.restarted` | A background runner stopped on a dependency failure and is being restarted. | Nothing, unless it repeats after the dependency is back; then read the cause. | operator | yes | elitea-main |
| `runner.stopped` | A background runner stopped for a reason that does not heal on its own, so Main is exiting. | Read the cause and fix it; compose or Kubernetes restarts Main. | operator | no | elitea-main |

### runtime

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `runtime.application_composition_invalid` | This agent or pipeline cannot run: its attachments form a circular reference, nest deeper than allowed, or include a pipeline that pauses where the pause cannot be continued. Review its attachments and change the one that breaks the rule. | Review the agent's attachments for a circular reference, excess nesting or a pause that cannot continue. | user | no | elitea-worker-rust |
| `runtime.application_composition_too_large` | This agent or pipeline cannot run: its attached agents and pipelines are too large to load together. Remove attachments or shorten their instructions. | Reduce the attachments or their instructions so they load together. | user | no | elitea-worker-rust |
| `runtime.authorization_failed` | Execution authorization failed. | Check the run's credentials and project permissions in Main's lines for this support reference. | user | no | elitea-worker-rust |
| `runtime.cancelled` | Execution was cancelled. | Nothing; the run was cancelled. | user | no | elitea-worker-rust |
| `runtime.cap_reached.browser_monthly_quota` | The run stopped because the project used its monthly cloud browser time. The task may be incomplete. Check what it completed before you continue. | Raise the project's monthly cloud browser quota or wait for it to reset. | user | no | elitea-worker-rust |
| `runtime.cap_reached.max_browser_seconds` | The run stopped because it reached the maximum cloud browser time an administrator set. The task may be incomplete. Check what it completed before you continue. | Raise the run's cloud browser time cap if the task needs more time. | user | no | elitea-worker-rust |
| `runtime.cap_reached.max_model_turns` | The run stopped because it reached the maximum number of model turns an administrator set. The task may be incomplete. Check what it completed before you continue. | Raise the run's model turn cap if the task needs more turns. | user | no | elitea-worker-rust |
| `runtime.cap_reached.max_records_read` | The run stopped because it reached the maximum number of records read an administrator set. The task may be incomplete. Check what it completed before you continue. | Raise the run's records read cap if the task needs more records. | user | no | elitea-worker-rust |
| `runtime.cap_reached.max_tool_calls` | The run stopped because it reached the maximum number of tool calls an administrator set. The task may be incomplete. Check what it completed before you continue. | Raise the run's tool call cap if the task needs more calls. | user | no | elitea-worker-rust |
| `runtime.code_deadline_insufficient` | The Code node could not start: too little time was left before the run's deadline. | Run it again, or give the run more time if this keeps happening. | user | no | elitea-worker-rust |
| `runtime.code_import_refused` | The Code node did not run because its code has an import that the Node.js runtime does not support. | Change the import that the message names: write its name as one plain text that starts with npm:, jsr: or node:. | user | no | elitea-worker-rust |
| `runtime.code_package_lock_mismatch` | The Code node did not run because a package it resolves differs from the integrity its package lock pins. | Check the node's Package lock against the package version you expect, or ask your administrator whether the package source changed. | user | no | elitea-worker-rust |
| `runtime.code_package_not_allowed` | The Code node did not run because it declares a package that the platform's Code package allowlist does not name. | Add the package to the Code package allowlist (Agent rules, Toolkits and runtime, Code packages), or remove it from the node. | user | no | elitea-worker-rust |
| `runtime.code_package_refused` | The Code node did not run because its code names a package that the Node.js runtime cannot install. | Change the package that the message names: start its name with npm: or jsr:, and use the same version in each import. | user | no | elitea-worker-rust |
| `runtime.code_preparation_cancelled` | Code dependency preparation was cancelled. Later nodes did not run. Review the existing attempt before retrying. | Review the existing preparation attempt before a retry. | user | no | elitea-worker-rust |
| `runtime.code_preparation_failed` | Code dependency preparation failed. Later nodes did not run. Share the support reference with your administrator before retrying. | Read the sandbox preparation lines for this support reference before a retry. | user | no | elitea-worker-rust |
| `runtime.code_preparation_unconfirmed` | Code dependency preparation could not be confirmed. The preparation job was not restarted. Later nodes did not run. Ask your administrator to reconcile the existing attempt before retrying. Share the support reference. | Reconcile the existing preparation attempt in the sandbox supervisor before a retry. | user | no | elitea-worker-rust |
| `runtime.context_budget_exceeded` | The model input exceeds the available context budget. Enable compaction, reduce attached content, or select a model with a larger context window. | Nothing on the platform; the user enables compaction, reduces content or selects a larger model. | user | no | elitea-worker-rust |
| `runtime.deadline_exceeded` | The execution deadline was exceeded. | Check what slowed the run in the Worker's lines; the run can be retried. | user | yes | elitea-worker-rust |
| `runtime.dependency_unavailable` | A required runtime dependency is unavailable. | Check the Worker's dependencies (database, NATS, Main); the run can be retried. | user | yes | elitea-worker-rust |
| `runtime.execution_input_field_limit.agent_settings` | The request cannot start because the agent instructions or settings exceed a platform input limit. Reduce the saved content or ask an administrator to inspect the support reference. This is not a model token limit. | Inspect the agent's saved instructions and settings for oversized content. | user | no | elitea-worker-rust |
| `runtime.execution_input_field_limit.chat_history` | The request cannot start because the conversation history exceeds a platform input limit before compaction can run. Start a new chat with the required context. Share the support reference if this repeats. | Nothing on the platform; the user starts a new chat. If it repeats, check the Worker's input limits. | user | no | elitea-worker-rust |
| `runtime.execution_input_field_limit.tool_configuration` | The request cannot start because the attached tool configuration exceeds a platform input limit. Reduce the attached tools or ask an administrator to inspect their schemas using the support reference. | Inspect the attached toolkits' schemas for oversized content. | user | no | elitea-worker-rust |
| `runtime.execution_input_field_limit.user_message` | The request cannot start because the user message exceeds a platform size limit. Shorten the message or attach the content as a file. This is not a model token limit. | Nothing on the platform; the user shortens the message or attaches it as a file. | user | no | elitea-worker-rust |
| `runtime.execution_input_limit` | The request cannot start because its input exceeds a platform size limit. Reduce the message, instructions, or attached context. This is not a model token limit. Share the support reference if the cause is unclear. | Nothing on the platform; the user reduces the input. Check the Worker's lines if the cause is unclear. | user | no | elitea-worker-rust |
| `runtime.fanout_agent_calls_pipeline` | A Map item or Parallel branch runs an Agent that calls a saved pipeline, which cannot run there yet. Use the saved pipeline directly as the Map worker or branch, or remove it from the Agent's tools. | Nothing on the platform; the user runs the saved pipeline directly as the Map worker or branch, or removes it from the Agent's tools. | user | no | elitea-worker-rust |
| `runtime.fanout_agent_tool_pipeline_unsupported` | A Map item or Parallel branch calls a saved pipeline tool it cannot run yet: one with a Code or Agent node, or called via another Agent or a saved pipeline's Agent node; remove that node or call the pipeline from the member's own Agent. | Nothing on the platform; the user removes the Code or Agent node from the pipeline tool, or attaches the pipeline to the Agent directly. | user | no | elitea-worker-rust |
| `runtime.fanout_deadline_insufficient` | The fan-out node could not start: too little time was left before the run's deadline for its items. | Lower the number of items, raise the node's concurrency, or give the run more time. | user | no | elitea-worker-rust |
| `runtime.fanout_member_failed` | The pipeline stopped because a Map item or Parallel branch failed (On Error is Stop, or every item failed). The other items finished first; later nodes did not run. Open Execution details to see the failed item. | Read the Worker's lines for this support reference to find the failed item or branch. | user | no | elitea-worker-rust |
| `runtime.incompatible_version` | The requested contract version is not compatible. | Align the Main and Worker versions; the command's contract version is not one this Worker serves. | user | no | elitea-worker-rust |
| `runtime.internal` | The runtime operation failed. | Read the Worker's lines for this support reference. | user | no | elitea-worker-rust |
| `runtime.invalid_input` | The execution input is invalid. | Read the Worker's lines for this support reference to see which input check refused the run. | user | no | elitea-worker-rust |
| `runtime.model_access_denied` | The model service denied access. Ask an administrator to check the model credentials and project permissions. | Check the model's credentials and the project's permissions for it. | user | no | elitea-worker-rust |
| `runtime.model_budget_exhausted.member` | Your budget in this project is exhausted. Requests are unavailable until the budget resets or an administrator raises your limit. | Raise the member's budget in this project or wait for it to reset. | user | no | elitea-worker-rust |
| `runtime.model_budget_exhausted.project` | The shared model budget of this project is exhausted. Requests are unavailable until the budget resets or an administrator raises the limit. | Raise the project's shared model budget or wait for it to reset. | user | no | elitea-worker-rust |
| `runtime.model_budget_exhausted.provider` | The model provider refused the request because of its own quota or billing. Ask an administrator to check the provider account. | Check the quota and billing of the provider account. | user | no | elitea-worker-rust |
| `runtime.model_budget_exhausted.unknown` | The model budget is exhausted. Ask an administrator to check the project budget or provider billing before retrying. | Check the project budget and the provider's billing. | user | no | elitea-worker-rust |
| `runtime.model_guardrail_blocked` | A content guardrail blocked this request, so change the content and try again, or ask an administrator which control stopped it. | Read the gateway's guardrail verdict for this support reference to see which control and stage blocked the content. | user | no | elitea-worker-rust |
| `runtime.model_provider_failure` | The model service reported an error while generating the response. Try again or select another model. An administrator can inspect the execution logs. | Read the gateway's lines for this support reference for the provider's error. | user | yes | elitea-worker-rust |
| `runtime.model_rate_limited` | The model service reached its request limit. Wait briefly and try again, or select another model. | Check the model provider's rate limits for this model. | user | yes | elitea-worker-rust |
| `runtime.model_request_rejected` | The model service rejected this request. Check the selected model and its settings, or ask an administrator to inspect the execution logs. | Read the gateway's lines for this support reference to see why the provider refused the request. | user | no | elitea-worker-rust |
| `runtime.model_request_too_large` | The model request exceeds the transport size limit. Reduce attached content or tool results. A larger token window alone may not resolve this. | Nothing on the platform; the user reduces attached content or tool results. | user | no | elitea-worker-rust |
| `runtime.model_response_invalid` | The model returned an incomplete or invalid response. Try again or select another model. Report repeated failures to an administrator. | Read the gateway's lines for this support reference; report repeated failures for one model. | user | yes | elitea-worker-rust |
| `runtime.model_response_unreadable` | The model's provider answered in a format the platform could not read; select another model, or ask an administrator to check which provider serves this model. | Check which credential the named model links; a model an OpenAI-compatible server serves needs an OpenAI, vLLM or Ollama credential. | user | yes | elitea-worker-rust |
| `runtime.model_timeout` | The model did not respond in time. Try again; if this continues, ask an administrator to check the model connection. | Check the model connection and the gateway's lines for this support reference. | user | yes | elitea-worker-rust |
| `runtime.model_unavailable` | The model service could not be reached or is temporarily unavailable. Try again; ask an administrator to check the connection if it persists. | Check the model provider's status and the gateway's connection to it. | user | yes | elitea-worker-rust |
| `runtime.output_continuation_exhausted` | Continuation could not finish. The model response is incomplete. | Read the Worker's lines for this support reference; the model kept stopping before the answer ended. | user | no | elitea-worker-rust |
| `runtime.output_contract_violation` | The answer did not have the format that the agent or pipeline node requires, and one retry did not correct it. Later nodes did not run. Change the instructions or the output contract, or select a different model. | Review the agent's instructions and output contract, or select a different model. | user | no | elitea-worker-rust |
| `runtime.output_projection_limit` | The run stopped because its output exceeded the delivery limit. Some results may be missing. Share the support reference with your administrator before repeating actions. | Read the Worker's lines for this support reference before the user repeats any action. | user | no | elitea-worker-rust |
| `runtime.pipeline_child_input_type_invalid` | The pipeline stopped because a mapped child input has the wrong type. Compare the Agent node's input mapping with the child pipeline's state types. The child and later nodes did not run. Review earlier completed actions before restarting. | Compare the Agent node's input mapping with the child pipeline's state types. | user | no | elitea-worker-rust |
| `runtime.pipeline_code_failed` | The pipeline stopped at a Code node. Check its source, selected input, and sandbox limits. Later nodes did not run. Share the support reference with your administrator before retrying. | Read the Code node's sandbox lines for this support reference. | user | no | elitea-worker-rust |
| `runtime.pipeline_definition_invalid` | The pipeline cannot start because its saved definition has an error, so open the pipeline, correct the error and run it again. | Nothing on the platform; the pipeline's author corrects the node or state variable that the details name. | user | no | elitea-worker-rust |
| `runtime.pipeline_input_invalid` | The pipeline stopped because a tool node has invalid input or a stale approval decision. Check its input mapping and restart only after reviewing completed actions. | Check the tool node's input mapping and any pending approval decision in the pipeline. | user | no | elitea-worker-rust |
| `runtime.pipeline_input_limit` | The pipeline stopped because a tool node input exceeds its size limit. Reduce the mapped input or use smaller batches. This is not a model context limit. | Nothing on the platform; the user reduces the mapped input or uses smaller batches. | user | no | elitea-worker-rust |
| `runtime.pipeline_node_type_not_available` | This pipeline uses a node type that is not available on this deployment. Open the pipeline to see which node, then remove or replace it. | Enable the node type on this deployment or replace the node in the pipeline. | user | no | elitea-worker-rust |
| `runtime.pipeline_prompt_limit` | The pipeline stopped because the prompt of a node is larger than its limit, so make the mapped input smaller or process it in parts with a Map node. | Nothing on the platform; the user makes the mapped input of the named node smaller. | user | no | elitea-worker-rust |
| `runtime.pipeline_result_invalid` | The pipeline stopped because a tool result does not match the node output mapping. Check the required fields and their types. Later nodes did not run. | Check the node's output mapping against the tool's result fields and types. | user | no | elitea-worker-rust |
| `runtime.pipeline_result_limit` | The pipeline stopped because a tool result exceeds the node state size limit. Use smaller batches or reduce the returned data. Later nodes did not run. | Nothing on the platform; the user uses smaller batches or returns less data. | user | no | elitea-worker-rust |
| `runtime.pipeline_tool_failed` | A pipeline tool call failed. Later nodes did not run. Review the support reference and completed actions before retrying; the tool may have started work. | Read the Worker's lines for this support reference and check the tool's target system before a retry. | user | no | elitea-worker-rust |
| `runtime.pipeline_tool_unavailable` | The pipeline stopped because its selected tool cannot run. Check the toolkit binding, permissions, and supported operation. Share the support reference with your administrator. | Check the toolkit binding, its permissions and that the operation is supported. | user | no | elitea-worker-rust |
| `runtime.recovery_frontier_agent_step` | This run stopped during an Agent step that cannot continue after a restart, so nothing after that step ran and nothing was repeated; check what the Agent completed, then start the run again. | Report the support reference to the platform team; an Agent step of a pipeline cannot continue after a Worker restart yet. | user | no | elitea-worker-rust |
| `runtime.recovery_frontier_unsupported` | This run stopped at a point where it cannot be safely continued. Nothing was repeated. Start it again, and share the support reference with your administrator if it happens again. | Report the support reference to the platform team; the run cannot continue from its checkpoint. | user | no | elitea-worker-rust |
| `runtime.recovery_refused` | An approved tool call may have started before the run stopped, and its result was not recorded. It was not repeated. Check the target system before retrying, and share the support reference with your administrator. | Check the target system for the tool call's effect before a retry; it was not repeated. | user | no | elitea-worker-rust |
| `runtime.resource_exhausted` | The execution exceeded an approved resource limit. | Read the Worker's lines for this support reference to see which limit was reached. | user | no | elitea-worker-rust |
| `runtime.result_refused` | The index result was refused by the platform. | Read Main's lines for this support reference to see why the index result was refused. | user | no | elitea-worker-rust |
| `runtime.toolkit_run_authorization_failed` | The platform could not authorize this tool run's credentials or context. | Check the tool run's credentials and context in Main's lines for this support reference. | user | no | elitea-worker-rust |
| `runtime.unsupported_capability` | Configuration type is not supported. | Check that the Worker version supports this configuration type; upgrade the Worker if it is older than Main. | user | no | elitea-worker-rust |

### sandbox

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `sandbox.job.dispatch_failed` | The sandbox supervisor could not dispatch or observe the code runtime. | Check the container or Kubernetes runtime health and ledger connectivity, then reconcile. | operator | yes | elitea-worker-rust |
| `sandbox.job.failed` | The sandbox code job failed or exceeded a runtime limit. | Inspect the job failure_code and runtime limits for this execution. | operator | no | elitea-worker-rust |
| `sandbox.kubernetes.job_failed` | A Kubernetes sandbox job operation failed or timed out. | Check Kubernetes pod status, RuntimeClass isolation, and API connectivity. | operator | yes | elitea-worker-rust |
| `sandbox.material.prepare_failed` | Sandbox material preparation failed before execution. | Check the sandbox material manifest and workspace volume permissions. | operator | no | elitea-worker-rust |
| `sandbox.preparation.failed` | Sandbox dependency preparation failed and could not produce a verified bundle. | Check dependency declarations, preparation network policy, and supervisor logs for this run. | operator | no | elitea-worker-rust |
| `sandbox.preparation.invalid_receipt` | Sandbox dependency preparation produced an invalid receipt or bundle metadata. | Inspect the preparation marker and supervisor receipt before retrying preparation. | operator | no | elitea-worker-rust |
| `sandbox.signal_report.unconfigured` | The sandbox supervisor cannot report security signals to Main. | Set every ELITEA_SANDBOX_SIGNAL_REPORT_* variable or none, and check the client certificate files they name. | operator | no | elitea-worker-rust |
| `sandbox.supervisor.exit_failed` | The sandbox supervisor exited with an error. | Check the supervisor configuration, runtime profile, and container health. | operator | no | elitea-worker-rust |

### secret

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `secret.destination_unknown` | The secret is limited to listed hosts, and this place does not name a host. | Use the secret in a toolkit field that names a host, or remove the allowed hosts of the secret. | user | no | elitea-main |
| `secret.host_not_allowed` | The secret is limited to other hosts, so it was not sent to this host. | Add the host to the allowed hosts of the secret, or use another secret. | user | no | elitea-main |
| `secret.hosts_required` | The secret has no list of allowed hosts, and this deployment requires one. | Add the hosts the secret is meant for to the secret. | user | no | elitea-main |
| `secret.hosts_unreadable` | The list of allowed hosts could not be read, so the secret was not used. | Try again. If it keeps failing, ask an administrator to check the service. | user | no | elitea-main |

### skill

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `skill.base_not_draft` | The skill chosen to be replaced has a base version that is not a draft, so it cannot be replaced. | Create a duplicate under a new name instead. | user | no | elitea-main |
| `skill.name_exists` | A skill with this name already exists in the project. | Choose Replace, create a duplicate under a new name, or cancel the import. | user | no | elitea-main |
| `skill.replace_ambiguous` | The archive holds several skills of one name, so Replace cannot tell which one is meant. | Create duplicates instead, or remove the repeated skill from the archive. | user | no | elitea-main |
| `skill.target_changed` | The skill chosen to be replaced is gone, was renamed or has changed since the import dialog checked it. | Check the import again and choose from the fresh list. | user | no | elitea-main |

### start

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `start.adhoc_unavailable` | This deployment cannot start a chat without an agent, so the message was refused. | Check that the agent runtime is configured on Main. | operator | no | elitea-main |
| `start.catalogue_unavailable` | This deployment has no project for published agents, so the published agent could not start. | Check that the public project is configured on Main. | operator | no | elitea-main |
| `start.conversation_gone` | The chat was deleted before the message was stored, so the message was refused. | No action is needed; the person can start a new chat. | operator | no | elitea-main |
| `start.db_action_invalid` | The database actions of the pipeline could not be authorized and frozen, so the message was refused. | Check the database nodes of the pipeline, their rules and the person's access. | operator | no | elitea-main |
| `start.document_invalid` | A stored settings document of the turn is not one valid JSON value, so the message was refused. | Save the agent or the chat settings again; report the support reference if it repeats. | operator | no | elitea-main |
| `start.history_invalid` | The chat history and its message references do not agree, so the message was refused. | Look at the chat's messages in the database; report the support reference. | operator | no | elitea-main |
| `start.http_action_invalid` | The HTTP actions of the pipeline could not be frozen, so the message was refused. | Check the HTTP nodes of the pipeline and save it. | operator | no | elitea-main |
| `start.internal_tools_invalid` | The chat or the agent names an internal tool the platform does not have, so the message was refused. | Correct the internal tools of the chat or the agent. | operator | no | elitea-main |
| `start.model_snapshot_invalid` | The frozen model settings of the turn are not valid, so the message was refused. | Check the model, its limits and its reasoning settings in the model catalogue. | operator | no | elitea-main |
| `start.nested_agent_invalid` | An agent or a skill that the agent uses is missing or cannot be used from this project, so the message was refused. | Open the agent and remove or replace the agents and skills that no longer exist. | operator | no | elitea-main |
| `start.project_context_invalid` | The frozen project context of the turn is not valid, so the message was refused. | Save the project context again; report the support reference if it repeats. | operator | no | elitea-main |
| `start.sender_not_participant` | The sender is not a participant of the chat, so the message was refused. | Add the person to the chat if access is intended. | operator | no | elitea-main |
| `start.skills_invalid` | The skills of the turn could not be read, so the message was refused. | Save the skills of the agent again; report the support reference if it repeats. | operator | no | elitea-main |
| `start.snapshot_invalid` | The frozen settings of the turn miss a required part, so the message was refused. | Report the support reference to the platform team. | operator | no | elitea-main |
| `start.source_refused` | The definition of the turn could not be stored as an unchanged source, so the message was refused. | Report the support reference; the stored definition or its receipt does not match this turn. | operator | no | elitea-main |
| `start.step_limit_invalid` | The step limit of the agent is outside the allowed range, so the message was refused. | Correct the step limit of the agent and save it. | operator | no | elitea-main |
| `start.target_invalid` | The saved data of the chat's responder is not in the form a turn needs, so the message was refused. | Look at the chat and its participants in the database; report the support reference if they look healthy. | operator | no | elitea-main |
| `start.turn_not_stored` | The chat changed between the check and the store of the message, so the message was refused. | The person can send the message again; report the support reference if it repeats. | operator | yes | elitea-main |

### toolkit

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `toolkit.access_invalid` | The toolkit's Access setting must be Read only or Read and write, so the toolkit was not saved. | Select Read only or Read and write in the toolkit form, then save again. | user | no | elitea-main |
| `toolkit.allowed_targets_invalid` | The toolkit's list of allowed targets has an entry in the wrong form, so the toolkit was not saved. | Write each entry in the form this toolkit type shows in the field, then save again. | user | no | elitea-main |
| `toolkit.allowed_targets_required` | The platform requires a list of allowed targets for this toolkit type, and the toolkit has none, so it was not saved. | Add the repositories or projects the toolkit may reach to its list of allowed targets, then save again. | user | no | elitea-main |
| `toolkit.always_draft_invalid` | The GitHub toolkit's Always Draft Pull Requests setting must be on or off, so the toolkit was not saved. | Turn the setting on or off in the toolkit form, then save again. | user | no | elitea-main |
| `toolkit.credential_unavailable` | The credential this toolkit uses was deleted or is not shared with you, so the turn ran without the toolkit. | Select an available credential in the toolkit, then save it again. | user | no | all |
| `toolkit.default_target_outside_allowed_targets` | The toolkit's default repository or project is not in its list of allowed targets, so the toolkit was not saved. | Add the default to the list of allowed targets, or change the default, then save again. | user | no | elitea-main |
| `toolkit.mcp_connection_closed` | The MCP server closed the connection before it answered, so its tools could not be listed. | Check that the URL names an MCP endpoint. | both | yes | elitea-main |
| `toolkit.mcp_connection_refused` | The MCP server refused the connection, so its tools could not be listed. | Check the port in the URL and that the server is running. | both | yes | elitea-main |
| `toolkit.mcp_host_unreachable` | The MCP server's host name does not resolve, or its host or port is not one this deployment connects to, so its tools could not be listed. | Check the host name and port in the URL; an administrator can allow a private host in the egress rules. | both | no | elitea-main |
| `toolkit.mcp_http_status` | The MCP server answered with an HTTP error status, so its tools could not be listed. | Read the status in the message: check the path and the credentials in the headers, or try again later for a 429 or 5xx. | both | yes | elitea-main |
| `toolkit.mcp_not_tls` | The MCP server did not answer the secure connection with TLS, so its tools could not be listed. | Check the scheme and the port in the URL: an https URL must name a port that serves HTTPS. | both | no | elitea-main |
| `toolkit.mcp_timeout` | The MCP server did not answer in time, so its tools could not be listed. | Check that the server is running and the URL is right, or raise the toolkit's timeout. | both | yes | elitea-main |
| `toolkit.mcp_tls_untrusted` | The MCP server's TLS certificate is not trusted or does not match its host name, so its tools could not be listed. | Check the URL, or ask an administrator to add the server's certificate authority. | both | no | elitea-main |
| `toolkit.oauth_discovery_failed` | The OAuth discovery endpoint could not be read, so the connection check could not find the identity provider. | Use an https discovery endpoint that publishes OAuth metadata; an administrator can allow a private host with ELITEA_MCP_OAUTH_EGRESS_ALLOWLIST. | both | no | elitea-main |
| `toolkit.operation_failed` | The server failed to complete the toolkit request. | Try again; if it repeats, report the support reference to the platform team. | both | yes | elitea-main |
| `toolkit.reuse_forbidden` | You may not attach the existing toolkit chosen for this import. | Create a new toolkit instead, or ask for the permission to edit toolkits. | user | no | elitea-main |
| `toolkit.reuse_unavailable` | The existing toolkit chosen for this import is no longer available in the project. | Run the import preview again and choose a toolkit from the fresh list, or create a new one. | user | no | elitea-main |
| `toolkit.settings_unresolved` | The toolkit's settings could not be resolved, so the request could not run. | Check the toolkit's credentials and configuration, then reload the page. | both | yes | elitea-main |
| `toolkit.web_provider_not_shareable` | This search provider's terms allow only a project's own key, so its key cannot be set for the whole platform. | Set the key in the project's own credentials instead. | both | no | elitea-main |

### webhook

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `webhook.connections_refused` | The owner's connections for this version are not ready for a run without a person. | Fix the connections named in the answer, then try again. | user | no | elitea-main |
| `webhook.grant_exists` | This webhook already has a grant to run tools without asking. | Withdraw the grant first, then make a new one. | user | no | elitea-main |
| `webhook.grant_forbidden` | This platform does not allow a webhook to run tools without asking. | Ask an administrator of the platform to allow it, or let the runs of this webhook ask for approval. | user | no | elitea-main |
| `webhook.grant_invalid` | The grant is outside the allowed limits. | Use a shorter end date or lower limits. | user | no | elitea-main |
| `webhook.grant_not_found` | This webhook has no grant to run tools without asking. | Read the webhook to see its state. | user | no | elitea-main |
| `webhook.grant_project_off` | This project does not allow a webhook to run tools without asking. | Ask an administrator of the project to turn it on, or let the runs of this webhook ask for approval. | user | no | elitea-main |
| `webhook.grant_refused` | The grant cannot be made for this webhook or these tools. | Read the reason in the answer, and change the webhook or the list of tools. | user | no | elitea-main |
| `webhook.kind_differs` | The chosen version is not the same kind as the webhook was made for. | Choose a version of the same kind, or make a new webhook. | user | no | elitea-main |
| `webhook.manage_required` | Only a project administrator may do this to a webhook. | Ask a project administrator. | user | no | elitea-main |
| `webhook.name_taken` | A webhook of this version already has this name. | Choose another name, or revoke the webhook that has it. | user | no | elitea-main |
| `webhook.new_owner_cannot_run` | The chosen member cannot run this agent or pipeline in this project. | Choose a member who may run it, or give the member the permission. | user | no | elitea-main |
| `webhook.no_owner_change_pending` | The webhook has no request to change its owner. | Read the webhook to see its state. | user | no | elitea-main |
| `webhook.not_owner` | Only the owner of a webhook may change it. | Ask the owner, or make a new webhook of your own. | user | no | elitea-main |
| `webhook.owner_change_pending` | The webhook already waits for a new owner to accept. | Cancel the request, or wait for the answer of the new owner. | user | no | elitea-main |
| `webhook.owner_unchanged` | The member is already the owner of the webhook. | Choose another member. | user | no | elitea-main |
| `webhook.revoked` | The webhook is revoked and cannot be changed. | Make a new webhook. | user | no | elitea-main |
| `webhook.rotation_in_progress` | A rotation of the secret of this webhook is still running. | Wait until the old secret has ended, or regenerate the secret to end it at once. | user | no | elitea-main |
| `webhook.run_permission_required` | You may not make or change a webhook for this version because you cannot run it. | Ask for the permission to run the agent or pipeline in this project. | user | no | elitea-main |
| `webhook.sample_event_ignored` | The event of the sample is not one the webhook admits. | Use an event from the filter of the webhook, or change the filter. | user | no | elitea-main |
| `webhook.secret_required` | This webhook needs the new secret from the sender to be sent in the request. | Copy the new signing secret from the sender and send it in the request. | user | no | elitea-main |
| `webhook.secret_unreadable` | The stored secret of this webhook could not be read. | Regenerate the secret. | user | no | elitea-main |
| `webhook.state_conflict` | The webhook is not in a state that allows this change. | Read the webhook to see its state, then try again. | user | no | elitea-main |
| `webhook.version_other_application` | A webhook can only move to another version of the same agent or pipeline. | Choose a version of the same agent or pipeline, or make a new webhook. | user | no | elitea-main |

### workload

| Code | What happened | What to do | Who sees it | Retry | Raised by |
|---|---|---|---|---|---|
| `workload.session_store_unavailable` | A runtime server cannot read workload sessions, so Workers are answered retry until the database is back. | Check PostgreSQL; Workers retry within their lease. | operator | yes | elitea-main |
