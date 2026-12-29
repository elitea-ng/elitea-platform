# The check of the GUID upgrade is linear in the runs, and a check that runs out of time is not proven

**What changed.** The count of numbers that name no object, which step A1 and the preflight of the copy run, read the project of each run once per row, project and column. On a database with about 1,000 projects and 50,000 runs it did not finish in 10 minutes, and the upgrade stopped with exit `3` and the text "context deadline exceeded". The count now joins the project of each run once, and the checks read in short transactions of at most 100 projects. In step A1 each check of the running database has its own time (settings 30 s, sealed secrets 2 min, vaults 2 min, numbers, keys and documents 8 min), and a check that ran out of time or lost its connection is reported as **not proven** in the block `NOT PROVEN BEFORE THE STOP`, not as a refusal.

**Who is affected.** Operators who upgrade from 8.x or 9.x to the GUID release on a deployment with many projects or runs. Before this change such an upgrade could not pass step A1. A deployment with a few projects is not affected.

**What to do.** Nothing. If an earlier attempt stopped with "context deadline exceeded", run the same `helm upgrade` again with this release. A line in `NOT PROVEN BEFORE THE STOP` needs no action: the same question is asked again on the copy, after the platform has stopped.
