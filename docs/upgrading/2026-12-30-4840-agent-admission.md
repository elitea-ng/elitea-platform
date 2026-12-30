# Starts at a full agent limit are answered early, and the guard reads fewer rows (#4840)

**What changed.** A start of an agent run that finds its capability at the admission limit is now answered with the existing `503` (`execution.capacity_busy`, `Retry-After: 1`) before the conversation's state is loaded, and a start whose key was already admitted is never refused. The reservation guard in PostgreSQL (migration `0454`, a new definition of the function `elitea_runtime.guard_agent_admission_reservation`) counts the active runs and open reservations only up to the limit, so a limit of 4096 no longer reads thousands of rows on every start. The limit itself, its range (1 to 4096) and the refusal codes are unchanged. A new metric, `admission_queue_age_seconds{capability}`, reports how long the oldest admitted run has waited for its command to be published.

**Who is affected.** Every install gets the migration. Operators who alert on the metrics port get one new gauge.

**What to do.** Roll the migration first, then elitea-main. The migration replaces a function and takes no lock on a table; it waits at most 10 seconds for a catalogue lock. Old pods keep working against the new function, and new pods against the old one, because the function's answers do not change. To change the limit, roll the new value and then run `elitea-admission-ctl set`.
