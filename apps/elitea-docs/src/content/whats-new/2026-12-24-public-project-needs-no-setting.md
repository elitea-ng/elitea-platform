---
date: 2026-12-24
order: 20
---

## The public project needs no setting

You no longer have to set `ELITEA_AI_PROJECT_ID` (or `platform.aiProjectId`) after the first start. When it is empty, the first project is the public project, as it was before the GUIDs. The upgrade job saves its GUID in the database, and the server uses it, and the LLM gateway gets it from the server. A new installation and an upgraded platform start with no manual step. A GUID that you set still wins.
