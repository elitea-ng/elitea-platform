# Project security view (#2413)

**What changes.** A project's **Settings** has a new **Security** row at
`/app/settings/security`: the selected project's security signals, with the
admin console's list and detail. It reads only the existing project routes
`GET /api/v2/elitea_core/security_signals/prompt_lib/{project_id}` and
`GET /api/v2/elitea_core/security_signals/prompt_lib/{project_id}/{signal_id}`,
which keep their `security.signals.project.view` gate. It calls no central
route.

**Who is affected.** Members who hold `security.signals.project.view` in a
project (the project's `admin` role, by default) see the new row. Members
without it do not, and the address sends them to the project's General
settings. Triage stays in the admin console: the project view shows a
signal's state only.

**No action needed.** No migration, no new setting, no route or contract
change.
