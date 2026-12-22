# Agent Evaluation: run limits count the agent's calls only, and an unpriced call is unknown (#4156, #4143)

The token and cost limits of an evaluation run (per case and per run) used to
add the judge's calls to the agent's. They now count only the agent's calls
(sub-agents included), which is the figure the scorecard's Consumption card
shows for the agent. A saved limit therefore allows more judge spend than
before: a run that stopped early at a limit now runs further, up to the same
number of agent tokens.

A model call the price catalogue does not price used to add $0 to the run's
cost, so a cost limit could not be reached and never read "unknown". The run now
records that it could not check its cost limit (`eval_runs.limit_unchecked`,
tenant migration 0262, a nullable column added with no backfill) and does not
stop on a cost it does not know. A cost limit that the priced calls have already
reached is still reached.

**Who is affected.** Projects that save run limits, especially cost limits on a
model without a catalogue price.

**What to do.** Review saved limits that were tuned to the old counting, and add
a price for the model in the catalogue if a cost limit must be enforced. Nothing
else is required; the migration runs with the upgrade.
