# Pipeline schedules: a time zone each, and a 5-minute minimum interval (#3782)

**What changed.** Client contract 1.133. Migration `tenant/0261_pipeline_schedule_timezone.sql`.

- `pipeline_schedules.timezone` is a new nullable column (an IANA zone name).
  NULL is UTC, so every existing schedule fires at exactly the instants it did
  before. `GET`/`PUT /pipeline_schedules/prompt_lib/{project_id}/{version_id}`
  (`getPipelineSchedule`, `savePipelineSchedule`) read and write `timezone`;
  `next_run` is computed in it. A save without `timezone` keeps the stored
  zone; `null` or an empty string sets UTC.
- A local time the clock skips fires once, at the instant the clock jumps; a
  local time the clock repeats fires once, at its first occurrence.
- An ACTIVE schedule whose next 1000 runs include two closer than 5 minutes is
  refused at save with `400` and the code `schedule_too_frequent`. An unknown
  zone (and `Local`) is refused with `schedule_timezone_invalid`; an expression
  with its own `CRON_TZ=` or `TZ=` prefix with `schedule_cron_timezone_prefix`.
  A paused schedule (`active: false`) is saved as it is.
- The tick never starts one schedule twice within 5 minutes.
- A pipeline run started by a schedule with no input of its own now begins
  with `[Scheduled execution triggered]` (it began empty).

**What you must do.** Nothing is required to upgrade.

- Schedules saved before the rule that run more often than every 5 minutes
  (for example `* * * * *`) keep running, but at most once every 5 minutes: the
  scheduler holds back a fire that would come within 5 minutes of the last one.
  They cannot be saved active again until the cron is changed to one whose runs
  are at least 5 minutes apart; pausing one is always allowed.
- Clients that send an every-minute or other too-frequent cron to
  `savePipelineSchedule` now get `400 schedule_too_frequent`. Review automation
  that creates schedules.
- The migration is additive and idempotent (`ADD COLUMN IF NOT EXISTS`); it is
  safe to run on a live system and needs no backfill. Rolling back the binary
  leaves the column unused.
