# Repositories, audit and signals: users are GUIDs (#4678, ADR-0068 Amendment 3)

**What changed.** elitea-main and elitea-scheduler read and write every person as a GUID. New audit rows, run steps and approval records hold
the GUID in a column beside the old number (`user_guid`, `actor_user_guid`). The old rows keep their number and are not changed. A legal hold
on a person, the retention of notifications and plan records, budgets per person and the outgoing security events name the person by GUID too.
`principal_ref` is `user:<GUID>`, and a personal project has the name `project_user_<GUID>`.

Legal holds and attestations have GUID ids too. The upgrade also converts the schedules of an index, the publisher of a version and the
sender of a mention. A schedule of a person whose account is gone is removed.

**Who is affected.** Operators who read these tables with their own SQL, and receivers of audit exports and security events: a person is a
string, not a number. The read tools of the administration MCP server take `user_id` as a GUID. In an export that is made after the upgrade, a row from before the upgrade shows its person as unknown.

**What to do.** Run the normal upgrade. Change your own queries and SIEM rules from the number to the GUID. An id that is not a GUID is
refused; it is never read as "no person" or "no limit".

A database can hold two projects with the name of one person's personal project, because the name was free text. The person keeps the oldest one
that they are a member of. The others keep their old name and are ordinary projects from then on.
