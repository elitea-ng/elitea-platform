# The gateway, the scheduler, the subapp host and the egress proxy use GUIDs (ADR-0068, #4477)

What changed: the LLM gateway, the scheduler, the sub-app host and the egress proxy read and write the id of a project, a toolkit or an agent only as a GUID in lower case with dashes. There is no number form any more.

- The gateway reads `ELITEA_AI_PROJECT_ID` as the GUID of the public project. A number, upper case or the all-zero GUID stops the gateway at start with a message that names the variable. An unset or empty value still means "no shared project".
- The identity header `X-Elitea-Project-Id` carries the GUID, and so does the project part of a member budget scope (`<project GUID>:<user number>`). The budget counters in NATS use these subjects: `gateway.budget.counter.<scope>.<scope id>.<period>`.
- The credential grant and its scope token that elitea-main sends with each gateway call are version 2: the project is the 16 bytes of the GUID. Version 1 is refused.
- A project's schema is named `p_` and the 32 hexadecimal digits of its GUID.
- The scheduler reads the GUID of a deleted project from the deletion journal, and the budget write-back reads `project_id` as a GUID.
- `egress-test-token` takes `-project <GUID>`.

Who is affected: operators who run the switch to GUIDs and set `ELITEA_AI_PROJECT_ID` for the gateway by hand.

What to do: set `ELITEA_AI_PROJECT_ID` of the gateway to the GUID that `elitea-migrate switch` reports for the public project (the Helm value `platform.aiProjectId` fills all copies). Nothing else needs a hand change.
