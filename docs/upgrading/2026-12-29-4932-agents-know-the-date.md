# Agents: every run knows the date, and `{{current_date}}` follows the person's time zone (#4932)

**What changed.** Every agent run is now told the date, with the weekday and the time zone, in one short note after the new message. The zone is the one the app of the person sends (web, desktop and mobile), a schedule's own zone, or UTC. `{{current_date}}` in instructions renders the same date in the same zone. Before, it was the date in the time zone of the worker container.

**Who is affected.** Authors of agents whose instructions use `{{current_date}}`, on a deployment whose workers do not run in UTC: they now get the date of the person's zone, or UTC. On the default images nothing changes for them. Messages that are already stored do not change and get no note.

**What to do.** Nothing. The main service and the workers can be updated in either order: while a worker of an earlier release still serves, its runs work as before and are not told the date, and a new worker with an earlier main service uses its own UTC date.
