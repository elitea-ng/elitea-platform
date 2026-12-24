# The upgrade to GUIDs: one automatic step, and what outside systems must change (#4486, #4487, #4459, #4479, #4480)

This one note covers the whole change to GUIDs. It replaces the notes of the same change that were never released: "what stops working" (#4486), "budget counters, agent state and ended runs" (#4479), "audit chains and SIEM schema v2" (#4480), "the gateway, the scheduler, the sub-app host and the egress proxy" (#4477), "the vector store, Inventory, DeepWiki and the code runner" (#4477) and "Entra sponsor groups" (#4475). It also makes the preparation steps of the two earlier notes on GUIDs (#4471: `STORAGE_GUID_COPIES`, #4472: `vector-guid-keys --run --since`) unnecessary. Those notes are not changed: they are history, and you may still follow them to shorten the window.

## What changes

Every project, chat, agent, pipeline, toolkit, MCP toolkit, skill, agent team and the versions of agents and skills get a GUID as their only identifier, inside and outside the platform. After the upgrade **an old number works nowhere**: not in an address, an API call, a file or a setting. The API is client contract 2.0. A number gets the same answer as a GUID that does not exist, with no hint, redirect or alias.

It happens in **one upgrade**. You run the normal upgrade of your platform (`helm upgrade`, an Argo CD sync, `compose up -d`). The job `elitea-migrate upgrade` takes a deployment from any running version straight to GUIDs. There is no preparation release, no snapshot to take, no mapping file to name, no flag and no question. It converts a copy of each database and swaps the names when every check passed. Before the swap, any failure puts the old servers back by itself. After the swap it only goes forward.

## Who is affected

Every operator, and every person or system that holds an address, an id or a client of the platform. A fresh install and a database that is already converted are not affected.

## What the operator must do

The platform is **down** from the first server stop to the end of the open step. The window grows with the database, the stored files and the vector points. The job prints an estimate before it stops anything, and a table of the real times at the end. [What the GUID upgrade does and how to read its log](https://github.com/elitea-ng/elitea-platform/blob/main/apps/elitea-docs/src/content/docs/deployment/guid-upgrade.mdx) has every step, the log, the exit codes and what to do when it stops (it is the page `deployment/guid-upgrade` of the documentation).

| What | Rule |
| --- | --- |
| Downtime | Plan it. Announce it after a rehearsal on a copy of your largest database and bucket: the estimate uses plan values, not measurements. |
| Time limit | Give `helm upgrade` a `--timeout` that fits the window. The log of the first step prints one (`helm_timeout`). A client that gives up early does not stop the job: run the same command again and it continues from its record. The job keeps its own limits: `upgrade.window.maxSeconds` (default 14400) and `upgrade.drain.runsSeconds` (default 600). |
| Disk | About 2.5 times the size of the database during the window. The job logs the size first. Free disk cannot be read through SQL on most services, so check it yourself: a full disk can stop the database server. The bucket needs room for the old and the new names until the clean-up. |
| Cloud identity | On a cloud where the object store is reached without a key (GKE, EKS, AKS), bind the identity of elitea-main to the ServiceAccount `<release>-main-upgrade` too, or set `main.migrations.serviceAccountName`. Without it the first step stops, and nothing was changed. `helm upgrade` prints the command. |
| Database rights | An administrator DSN whose role may `CREATE DATABASE`, is a member of the owner role and may end other sessions. With `dbInit` on it is the `dbInit` Secret. With `dbInit.enabled: false` set `upgrade.database.adminExistingSecret` and `upgrade.database.adminKey`: the render fails without them. |
| Kubernetes | Version 1.29 or later (a native sidecar runs `elitea-vector`). A Role in the release namespace is created by the chart: it scales Deployments, patches CronJobs and KEDA ScaledObjects, reads and deletes Jobs, reads Pods. With network policies on, set `upgrade.kubernetesApi.egress`. |
| compose and podman | The job stops containers through the container socket, which is **root on the host**. Prefer a socket proxy that allows only list, stop and start. With podman set `ELITEA_CONTAINER_SOCKET_HOST` and run `podman system service`. |
| Rollback | **Never** use `--atomic`, `--rollback-on-failure`, `helm rollback` or an automatic rollback of Argo CD across this upgrade. An old image refuses to start on the converted database. Before the swap the job returns the platform by itself. The Argo CD Applications of this repository set `retry.limit: 0`. |
| After the swap | There is **no automatic return**: a new server may already have written. If the open step fails, the platform stays in maintenance, the old database is kept as `<name>_pre_guid`, and the exit code is `7`. Fix the cause and run the open step again. |
| Clean-up | For `upgrade.keepDays` (default 14) the old database, the old file names, the numeric vector keys and the old counters stay. A daily job then removes them. Keep your own backups: the old database is not one. |
| Keep the mapping | The mapping of old numbers to GUIDs is the table `elitea_audit.guid_number_map` in the converted database. Only the owner role can read it. The platform role gets a read right for one purpose, to find the old database of a project in a legacy PgVector store. The table is in every backup. How to look up an old number is in [Object ids and client contract 2.0](https://github.com/elitea-ng/elitea-platform/blob/main/apps/elitea-docs/src/content/docs/reference/object-ids.mdx). Its SHA-256 is in the closing events of the old audit chains. `elitea-migrate upgrade mapping-export` writes it as a file. Keep it as long as the audit evidence and as long as an outside system may hold an old number. |

## Decided by rule, not by a question

- **The public project:** the configured one, else the project that holds the most published copies, else the one with the lowest number. The choice is logged.
- **A new installation:** the first project takes the GUID of `ELITEA_AI_PROJECT_ID` (`platform.aiProjectId` on Helm) when it holds a GUID, so a values file can name the public project before the first start. Without it the GUID is random and the log of the upgrade job names it. A value that is no GUID stops the job before anything is written; the old number `1` is translated as in an upgrade. An upgrade of an existing database never renames a project because of this setting.
- **The object store:** step A1 writes, lists, reads and deletes one probe object in each bucket with the identity of the upgrade job, so a wrong binding of a cloud identity stops the upgrade before anything is stopped.
- **An old number in a setting** (`ELITEA_AI_PROJECT_ID` and its aliases, `SUPPORT_PROJECT_ID`): the upgrade translates it with the mapping and stores the GUID in the database. The new elitea-main uses the stored GUID and logs it. The LLM gateway asks elitea-main for the same answer at its start, and the web app gets the id from the server, so **nothing has to be set after the upgrade**. An empty setting means the first project, as before. You may replace the number by the GUID later, in `platform.aiProjectId` (Helm) or `ELITEA_AI_PROJECT_ID` (compose), and in `SUPPORT_PROJECT_ID` if you set that: read it from the log of elitea-main or with `SELECT id, name FROM centry.project ORDER BY name`.
- **A reference to an object that no longer exists:** the rule that the list of id columns gives for that column.

## Settings and services that name a project

The services that read an id now read only the GUID in lower case with dashes. A number is refused.

| What | What changes | What to do |
| --- | --- | --- |
| `ELITEA_AI_PROJECT_ID` of the LLM gateway (`platform.aiProjectId` on Helm) | A GUID is used as it is. For an old number or an empty value the gateway asks elitea-main at its start, and it is not ready until elitea-main answers. A number that elitea-main cannot translate, an upper-case GUID or the all-zero GUID stops the gateway with a message that names it. | Nothing. You may set the GUID later. The chart value fills all copies. |
| `ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS` and the `sponsor_groups` of the file named by `ELITEA_ENTRA_AGENT_ID_CONFIG_FILE` | The key of a project is its GUID: `default=<group id>,<project GUID>=<group id>`. The upgrade translates the project numbers inside the variable and keeps the other entries. The file is read by elitea-main: it translates a number key with the project numbers that the upgrade stored, logs the GUID, and leaves out (and logs) a number that names no project. | Nothing before the upgrade. Replace the numbers by the GUIDs afterwards (the log names them; the project page and `GET /api/v2/projects` show them). |
| The identity header `X-Elitea-Project-Id` and the member budget scope | They carry the GUID. A member scope is `<project GUID>:<user number>`. The budget subjects in NATS are `gateway.budget.counter.<scope>.<scope id>.<period>`. | Nothing. The upgrade moves the counters. |
| The grant and scope token that elitea-main sends with a gateway call | Version 2. The project is the 16 bytes of the GUID. Version 1 is refused. | Update elitea-main and the gateway together. The chart does this. |
| Schemas of projects | `p_` and the 32 hexadecimal digits of the GUID, not `p_7`. | Update your own queries and monitors. |
| `egress-test-token` | Takes `-project <GUID>`. | Update your scripts. |
| elitea-vector | Reads and writes the keys `project_guid` and `toolkit_guid` only. The upgrade copies every old point to the new keys with its vector. Old points stay for the keep time, then the clean-up deletes them. | Nothing. Qdrant needs room for the copies until then. |
| DeepWiki and Inventory | One migration each (`0013_guid_ids` and `0014_guid_ids`) gives every `project_id` and `application_id` column the type `uuid`. The upgrade converts their rows, also when a service has a database of its own. Every wiki and graph is kept. | Run the migrations of both services after the upgrade, as always. A migration that stops because a table still holds numbers says that the upgrade did not run: run it first. |


## When the upgrade stops

A stop is a clear log line before the swap, and everything is as it was. Only these cases need a person, because no rule can settle them without losing data: a stored secret that does not open; two objects that store the same GUID elsewhere; a required reference to an object that does not exist where no rule is given; an audit export that stays behind because its receiver is dead; a column of DeepWiki, Inventory or the agent-state database that holds neither a number nor a GUID.

## What each outside person must do

The platform cannot tell these systems. Send this part of the note to them **before** the upgrade is announced.

| What | What stops working | What to do |
| --- | --- | --- |
| Addresses of pipeline triggers made before the webhook resource | The old address `/api/v2/pipeline_trigger/<project>/<token>` always answers `401`. Calls are refused, and their events are **lost and cannot be recovered**. Old triggers are not copied to a new address. | Before the upgrade: create a webhook for each trigger, copy its address (`/api/v2/hooks/<GUID>`) into the calling system, and check that it works. The webhook list shows when each old address was last called. Webhooks made with the resource need no step. |
| MCP addresses, and tokens bound to them | The address with a project number answers like an unknown project. A token that was bound to it is no longer valid. | Enter the new address in each MCP client and sign in again. |
| Receivers of webhooks that the platform sends | The `project_id` in the event is a GUID, not a number. | Change the receiver to accept a GUID. |
| SIEM receivers | Events have schema `elitea.audit.v2`. Project, agent and other ids are GUIDs under the same names; `tenant.project_id` is a GUID or null, `chain.partition` of a new chain is a GUID, and the CEF line carries the project as `eliteaProjectId`. There is no period with both versions. Older events keep their numbers. | Read version 2. Change every rule and dashboard that filters on a project or agent number. An index that stored a number may need a new mapping. Update `tools/audit-export-verify`. Wait until every audit event is delivered before the upgrade: the job waits too, and stops when an export stays behind. |
| Audit chains and pages | The admin chain and every security chain end at the upgrade and new chains start (partition: the nil GUID for the platform, the project GUID for a project). Old evidence is not changed and still verifies. The audit pages of a project start empty. | Use the platform-wide export for events before the upgrade. The mapping joins the old numbers in those events to the GUIDs. Legal holds keep the old number next to the GUID, so an old hold still protects old evidence. |
| SCIM and access reviews | The entitlement values contain the project and agent id, so every entitlement has a new value. | Read all entitlements again after the upgrade. An access review shows new entries for old ones. |
| Python SDK and your own scripts | Calls with a number fail with `403` or `404`. A personal token gets no `426`, only these errors. | Update the SDK. Pass ids as strings. Read the new ids from the API. |
| CLI and Pi | The binding file holds a project number. | Update both, then choose the project again. |
| Desktop and mobile apps | An app accepts one contract version. The old version asks for the update or says it does not support the server. The new version starts with an empty local cache and no selected project. | Send local drafts before the upgrade. Update the app on the day of the upgrade. The new mobile version is approved in both stores and released that day. |
| Bookmarks, links in mails and chats, chat links, tickets | A link with a number opens nothing. | Open the object from the app and save the new link. Use the mapping to find the new id of an old link. |
| Agent export files that hold numbers | They name objects by their old numbers. | Export again after the upgrade. |
| Paused and running runs | The job waits `upgrade.drain.runsSeconds` for open runs. Every run that is still open or paused is ended with the reason `platform_upgrade`. A paused run is not resumed. Open approvals and waits end with it. In the chat it reads "Run ended by an upgrade" and the person can start it again. | Finish runs before the upgrade. |
| Budget counters | The job moves every counter of the gateway (`GATEWAY_BUDGET`) to the subject with the GUID of the project, after it waited until each counter equals its ledger row. The old subjects stay for the keep time. | Nothing. A counter that does not settle returns the platform to the old state, and the log names it. |
| Uploads in progress | A file that a person or a worker is sending when the servers stop is not kept. The job does not wait for the upload addresses that old servers gave out (15 minutes): nobody can finish such an upload on the new platform, so waiting would only make the downtime longer. | Tell people to finish uploads before the upgrade. |
| Rules of the security signals | The counters of the rules start from zero, because their keys were made of numbers. A rule that counts over a long time has fewer events to count at first. | Nothing to change. Expect a short period with fewer alerts of the counting rules. |
| Agent worker sessions and the agent-state database | The sessions of the agent worker are deleted, and the project columns of the agent-state database become GUIDs. | Nothing. The next turn builds the session again from the chat messages. Set `AGENTSTATE_DATABASE_URL` if you use a database of its own for it: without the URL the job logs a warning and cannot convert that database. |
| Database operators | The names of project schemas change from `p_7` to `p_` and 32 hexadecimal digits. The platform database is a copy that was renamed. | The schema of a project is `p_` and its GUID without hyphens. Look up a number in the mapping. Update your own queries and monitors. The new database has the grants and the settings of the original. |

Nothing in the part for outside people needs action until the upgrade is announced.
