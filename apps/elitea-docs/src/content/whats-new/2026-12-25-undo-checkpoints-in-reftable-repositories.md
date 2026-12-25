---
date: 2026-12-25
---
## Undo points are pruned in folders whose git uses the reftable format

In the desktop app, a Local work folder whose git repository keeps its references in the reftable format (`git init --ref-format=reftable`) used to keep every undo point it ever made: the old ones were never removed. They are now pruned like those of any other folder, down to the number the app keeps for a thread, and a new undo point is stored with the same rights as before.
