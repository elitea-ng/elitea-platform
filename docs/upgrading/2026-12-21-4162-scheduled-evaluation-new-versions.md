# Scheduled evaluation: default versions are scored too, which adds model spend (#4162)

What changed: a release gate suite with **Re-evaluate every (days)** set scored only the published release (ADR-0040). A new routine, `main.scheduled_evaluation` (every 5 minutes), now also scores the agent's default version, published or not. It starts a run when the version has no scheduled score, when it changed, or when its score is older than the period. These scores are ordinary evaluation runs with the trigger `offline_batch`. They are not release gates and change no verdict, certification or release.

**New spend after the upgrade.** The runs start without a person. After the upgrade, each agent with such a suite is scored once if its default version differs from its release, or if it has no release. The limits are:

- one attempt per agent in 24 hours, and 15 minutes without a change before a new or changed version is scored;
- one run per scheduled suite in an attempt: at most 10 suites of 10 cases, with one agent call and at most 5 judge calls per case, so at most 600 model calls per agent in 24 hours;
- at most 4 agents in the deployment and 1 agent in a project with unfinished scheduled runs.

The runs are made for the user who last saved the schedule, and that user must still have `models.applications.evaluation.run.create`. The project's budget applies. A refused attempt waits 24 hours.

Who is affected: deployments that have a gate suite with a re-evaluation period. This query counts the agents that take part:

```sql
SELECT count(DISTINCT (tenant_project_id, application_id))
FROM elitea_lifecycle.release_gate_suites
WHERE reevaluate_every_days IS NOT NULL;
```

What to do: nothing, if you accept the spend. To turn it off:

- **For the deployment:** open **Schedules and tasks** in the admin console and switch `main.scheduled_evaluation` off. The re-evaluation of published releases (`main.release_gate`) goes on. The routine appears on the page after the first start of the new version. To stop it before its first run, turn maintenance mode on before the upgrade, switch the routine off, then turn maintenance mode off.
- **For one agent:** clear **Re-evaluate every (days)** in its release gate suites. This also stops the re-evaluation of its release.

Also changed: maintenance mode now pauses the start of scheduled release gates (gates in progress still settle), and `main.release_gate` takes the due agents of the projects in turn.

Migration: shared 0401 adds the table `elitea_lifecycle.scheduled_evaluations`. It changes no existing row and adds no permission.
