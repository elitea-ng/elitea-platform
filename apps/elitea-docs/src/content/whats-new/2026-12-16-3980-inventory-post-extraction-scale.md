---
date: 2026-12-16
---
## Inventory runs no longer slow down as the graph grows

The steps that follow the model reading of a source (community detection, community labels, relation matching) now take time in step with the graph's size. Before, they took longer than the graph grew: a second source added to a graph of about 30,000 entities spent over an hour on them. A community that did not change keeps its label without a new model call. The progress row and the run result now show how long each step took. See [Watch a running ingestion](/integrations/apps/inventory#watch-a-running-ingestion).

Documents now produce far fewer, more useful entities. Markdown and other text files are read in larger pieces, and for each piece the model names at most 10 significant entities instead of every heading and common term, so a design document gives tens of entities, not about a thousand, and costs about a quarter of the model calls. New and changed documents get the new extraction; to apply it to documents already in a graph, run a full rebuild of their source. A run stopped before this update does not reuse what it had read. See [Estimate before a run](/integrations/apps/inventory#estimate-before-a-run).
