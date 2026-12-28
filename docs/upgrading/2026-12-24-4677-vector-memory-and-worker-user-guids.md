# Personal memory and the agent worker: users are GUIDs (#4677, ADR-0068 Amendment 3)

**What changed.** The owner of a personal memory in the vector store is the GUID of the person, in the point and in its id. The upgrade
copies every personal memory to its new owner, with its vector and its text, in the same step that moves the vector points to the project
GUIDs. The agent worker reads the author of a saved agent as a GUID only, and the Inventory engine reads its verified caller as a GUID only.

**Who is affected.** Every operator with memory toolkits. Roll elitea-main, the worker, elitea-vector and the Inventory engine together:
a number in one of these fields is refused.

**What to do.** Run the normal upgrade. The personal memories of a person who no longer exists, and memories whose owner cannot be read,
are not copied. The job logs a warning for each group and counts the points in `unresolved_points`. The clean-up after `upgrade.keepDays`
removes them with the other old points of the project.
