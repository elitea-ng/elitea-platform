# Agents: every run knows the date, and `{{current_date}}` follows the run's time zone (#4932)

**What changed.** Each chat turn, schedule run, webhook run, heartbeat, evaluation case and API run tells its agents the date: one platform note after the new message, and at the end of the system text of a pipeline model node. The zone is the one the client sends with the message (`time_zone`, an IANA name, optional; the web, desktop and mobile apps send it), a schedule's own zone, or UTC. The contract version stays 2.2 and the field is additive: `ChatSendRequest` and `ChatRegenerateRequest` gain an optional `time_zone`. The run input gains an optional `run_clock` (field 85 of `AgentExecutionInputV1`); workers are upgraded before Main, because a worker of an earlier release refuses the tag. `{{current_date}}` in instructions now renders the run's date in the run's zone. Before, it was the date in the worker container's own time zone.

**Who is affected.** Authors of agents whose instructions use `{{current_date}}`, on a deployment whose worker containers run in a zone other than UTC: the date they get now follows the person's zone or UTC. On the default images, which run on UTC, nothing changes for them. Messages already stored get no note and are not changed.

**What to do.** Upgrade the workers before Main, as for every new input field. Nothing else is required.
