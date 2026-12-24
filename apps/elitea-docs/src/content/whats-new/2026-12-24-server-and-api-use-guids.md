---
date: 2026-12-24
---

## The API, the MCP tools and the settings name objects by GUID

Projects, agents, versions, toolkits, skills, chats and teams have no number any more. Every address, query value, request body and answer of the API carries the GUID in lower case with dashes. An address or a filter that holds an old number answers like an unknown GUID: not found, or an empty list. A request body that holds a number or other text for such an id is refused as a malformed body. The tools of the admin MCP server take the GUID of a project too, for example `plan_set_budget`.

The setting for the public project (`ELITEA_AI_PROJECT_ID`, `platform.aiProjectId` on Helm) is the GUID of the project. It has no default. After a fresh install or an upgrade, read the GUID with `SELECT id, name FROM centry.project ORDER BY name` and set it. The upgrade translates an old number in this setting and in `SUPPORT_PROJECT_ID` and stores the GUID, so elitea-main starts with it. The LLM gateway and the web app read the setting themselves, so put the GUID in it after the upgrade.

Pinned configurations stay pinned through the upgrade. If your old PgVector store was never retired, deleting a project still drops its old database: the upgrade keeps the old number of every project in a table that only the owner role writes and the platform role reads, and the old database is found by that number.
