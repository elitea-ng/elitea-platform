# The minute schedule pass stays fair when the platform refuses work (ADR-0078, #4875)

**What changed.** The pass that starts due pipeline schedules visits the tenants in name order and looks at no more than 256 due schedules at a time. A run that the platform refuses for lack of capacity is not stamped, so its schedule stays due. Before, every pass started at the first tenant again, so for as long as the platform refused runs, the tenants late in the order could wait for ever.

Now:

- The pass remembers the last tenant it finished and the next pass starts after it, then wraps around. A pass that visits every tenant clears the memory, unless a run was refused for lack of capacity: then the next pass starts with the tenant that was refused first, or with the one after it when that tenant already started a run. So the tenants take turns when places become free one by one.
- When the platform answers "no capacity" for a kind of run (a pipeline run, or a turn on a thread), the pass does not ask again for the other schedules of that kind. Schedules of another kind in the same pass still start. The schedules that were refused or not asked are not stamped and stay due. The pass is tried again after about 5 seconds, spread by plus or minus 20% so that several replicas do not come back in the same second.
- A schedule whose last answer was a skip that does not clear by itself (its author lost the right to run it, its version is gone, or its mandate is not usable) is looked at after the ones that run, with a budget of its own and a start that moves every minute. Before, a tenant with 256 or more such schedules could use up the pass at every minute while the healthy ones after them never ran.
- The cursor only chooses the order. It never marks a schedule as run, so a lost cursor only means the next pass starts at the first tenant, as before. No schedule is skipped for good and none runs twice in one slot.
- New gauge `pipeline_schedule_due_not_started` on the main service: how many due schedules the last pass looked at and did not start.

**Database.** Shared migration 0457 creates one small table, `elitea_runtime.schedule_pass_cursors` (one row). It takes no lock on an existing table.

**Who is affected.** Everyone who uses pipeline schedules. Nothing to configure.

**What to do.** Nothing. If a run is refused for capacity, the schedule run is started in the next pass after capacity returns; it is not lost.
