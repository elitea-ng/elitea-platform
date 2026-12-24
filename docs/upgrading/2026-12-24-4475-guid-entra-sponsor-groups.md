# Entra agent identity: sponsor groups are named by project GUID (#4475, ADR-0068)

**What changed.** `ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS` (and `sponsor_groups` in the block) takes the GUID of a project
as the key, not its number: `default=<group id>,<project GUID>=<group id>`. A key that is a number, or any text that is not
a project GUID, stops elitea-main at start with the error `sponsor group key ... must be "default" or a project GUID`.

**Who is affected.** Only deployments that map a project to its own sponsor group. A deployment with the `default`
group alone changes nothing.

**What to do.** Before the upgrade to GUIDs, replace each project number in the setting with the GUID of that project
(the project page and `GET /api/v2/projects` show it). Keep the `default=` entry as it is.
