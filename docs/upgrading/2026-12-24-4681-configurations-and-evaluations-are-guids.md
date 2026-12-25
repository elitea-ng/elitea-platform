# Configurations, tags, memory, triggers, rules and evaluations are GUIDs (#4681, #4680, ADR-0068 Amendment 3)

**What changed.** The upgrade gives a GUID to every configuration, tag, memory entry, agent and skill folder, pipeline trigger, schedule,
webhook delivery, index record, HTTP and database action rule and run cap, and to every evaluation dataset, case, dimension, suite, run,
result and score, and every monitoring run. Lists, "the latest run" and "the first configuration of a type" give the same row before and
after the upgrade, because they use the time or the internal order of the rows and never the GUID.

**Who is affected.** Every operator who upgrades, and everybody who calls these routes from a script. A number is refused.

**What to do.** Run the normal upgrade, and read these points:

- **Agent memory.** The entries keep their text. Their vectors are made again after the upgrade, so the embedding model of each project
  must answer. Until then a search by meaning can miss an entry.
- **HTTP action rules.** `configuration_id: null` means "no credential". An update without the field keeps the credential.
  The record of an HTTP effect whose rule was deleted before the upgrade is removed.
- **Evaluations.** A case, a dimension or a run that was deleted before the upgrade gets one GUID in the mapping table, so old scores still
  belong together. The usage records of evaluation calls name the new run. The calls of a deleted run keep their old text.
- **People who were deleted before the upgrade.** A record that must name who did something, for example who made an action rule, keeps a GUID
  that belongs to nobody. The mapping table has it under the kind `deleted_user` with the old number.
- **Clean-up.** The old vectors of agent memory are removed after `upgrade.keepDays` like the other old points.
- **Variables of an agent version** have no id in the answer. Use the name.
