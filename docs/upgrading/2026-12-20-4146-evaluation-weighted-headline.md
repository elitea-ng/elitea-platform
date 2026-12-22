# Agent Evaluation: the overall score of a new run is weighted (#4146)

The overall score of an evaluation run was the plain mean of every result. It now
applies the dimension weights saved with the run: each case is scored by the
weighted mean of its dimensions, and the overall score is the mean of the cases.

**Who is affected.** Anyone who compares an overall score across the upgrade, or
who sets a release gate or a monitor on it. The release gate criteria read each
dimension's own mean and are not changed.

**What to do.** Nothing is migrated. A run that started before the upgrade keeps
its stored score, and its scorecard says it is the plain mean. A run that is
still queued or running when the upgrade lands also keeps the plain mean: the
rule is frozen when the run starts (`snapshot.headline_rule`, absent on those
runs). Only runs started after the upgrade are weighted, so do not compare the
overall score of a run from before with one from after without allowing for the
rule.
