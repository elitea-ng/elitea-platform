---
date: 2026-12-21
order: 9
---

## Index schedules run, and saved settings show what is really stored

An index schedule that is on now runs at its time on every deployment that runs indexing. Before, scheduled indexing was off by default and nothing said so. A schedule that was not run before starts at its next regular time. See [Schedule re-indexing](/how-tos/indexing/schedule-indexing).

A new index is one **Indexed** entry in History. A bucket's retention can be set in days, weeks, months or years (files are deleted only if an administrator turned on [file cleanup](/console/schedules-and-tasks#index-schedules-and-the-maintenance-sweeps)), the New bucket form says what a name must look like, and a file search with no match no longer says that the bucket is empty. See [Artifacts](/menus/artifacts).

A new agent or pipeline marks `base` as its default version, a fork copies only the sub-agents and toolkits of the version you fork, and an agent tool that the deployment cannot run can no longer be switched on and then lost on save. In the AI configuration, a model that you add appears in the default lists straight away, and **Revalidate** says why a credential or model is not usable.
