---
date: 2026-12-15
---
## Pipeline schedules: pick a time zone, and a 5-minute minimum

A pipeline schedule now runs in a time zone that you choose. The schedule card has a **Time zone** field, starting from your browser's zone for a new schedule, and **Next run** is shown in that zone. Schedules saved before this keep running in UTC. A schedule must run at least 5 minutes apart: a cron expression that would run more often is refused when you save it, with a message that says why. A pipeline run that a schedule starts without an input now begins with `[Scheduled execution triggered]`. See [Webhooks and pipeline triggers](/how-tos/credentials-toolkits/webhooks-and-triggers#schedule-time-zone-and-frequency).
