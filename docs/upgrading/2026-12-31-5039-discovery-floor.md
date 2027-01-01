# Runs that Auto-discovery starts ask before each change (#5039)

- **What changed.**
  - Past **Legacy**, the release guard of Auto-discovery (Console › Agents › Agent rules › Approvals › Auto-discovery) now also makes every agent and pipeline that Auto-discovery starts, and everything they start, ask a person before each call that is not known to only read.
  - `elitea-main` sends the rule to the worker with the run. Such a run goes only to a worker that can read the rule, so no order of upgrade is needed. A launch from a worker that does not confirm the rule is refused with `discovery.floor_unsupported`.
- **Who is affected.** Deployments that move the release guard past **Legacy**. With **Legacy**, the default, nothing changes.
- **What to do.**
  - Nothing for the upgrade itself. A run past **Legacy** waits until a worker of this version is there to take it.
  - A run that waits for an answer while you move the guard past **Legacy** cannot start another agent or pipeline. Send the message again to start a new run. A run that began with the rule keeps it when you move the guard back.
