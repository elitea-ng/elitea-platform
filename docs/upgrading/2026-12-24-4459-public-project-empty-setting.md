# An empty public project setting keeps its meaning: the first project (ADR-0068)

**What changed.** When `ELITEA_AI_PROJECT_ID` (or `platform.aiProjectId`) is empty, the public project is the first project of the
platform, as it was before the GUIDs. The upgrade job stores the GUID of that project in the database
(`centry.platform_config`, section `upgrade_settings`, key `public_project`, marked as the default). elitea-main reads it there, and the LLM
gateway asks elitea-main for it (its database role has no right on that table). An old number in the gateway setting
(`llmGateway.env.ELITEA_AI_PROJECT_ID: "1"`) is translated by elitea-main in the same way, and the gateway logs that the
setting can be changed or removed. A GUID in the environment always wins over it.

**Who is affected.** A platform that never set the variable and that relied on the default. Before this change, a new
installation without the setting stopped elitea-main with `ELITEA_AI_PROJECT_ID is required`, and an upgraded platform
either stopped in the same way or had no public project.

**What to do.** Nothing. Run the normal upgrade (`helm upgrade`, an Argo CD sync, `compose up -d`); the job stores the default.
You do not read a GUID from the log any more. Set the variable only to name another project than the first one. If the
platform has no project number 1, nothing is stored and the setting must be given.

**One rule stays.** With the Configurations plane off, a value that you wrote in `ELITEA_AI_PROJECT_ID` is still refused. The
stored default is not a value that you wrote, so it is accepted in that state.
