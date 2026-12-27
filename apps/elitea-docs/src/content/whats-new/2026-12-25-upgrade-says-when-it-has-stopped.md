---
date: 2026-12-25
order: 32
---

## The upgrade tells you when it has stopped, and what to type

When the upgrade job stops and the platform stays in maintenance, nothing used to say so: `helm upgrade` printed only that a hook failed. Now the end of the job's log, the termination message of its pod and the watchdog (every five minutes, for a job that was killed) print a plain note: where the upgrade stands, whether the platform is in maintenance, and the command to go on or to go back. After the swap there is no way back by name, and the note says that too. A new suspended CronJob in the chart starts the open step with one `kubectl create job --from=` line.
