---
date: 2026-12-11
---
## Indexes stay searchable after a failed reindex, and follow the Index data tool

**A failed or stopped reindex keeps the index searchable.** When a reindex of an index that already holds data fails or is stopped, **Run** stays available and search answers from the data of the last good run. The same holds while a reindex is in progress. A first run that fails before storing anything still has nothing to search, and neither does a reindex with clean index turned on, which empties the index partway through. The build controls follow the saved toolkit, so save a change to the tool selection before indexing. See [Use the Indexes tab](/how-tos/indexing/using-indexes-tab-interface).

**Turning off Index data turns off indexing.** When a toolkit selects some tools but not **Index data**, the Indexes tab disables add index, **Index**, **Reindex**, **Save & Reindex** and turning a schedule on, with "Enable the “Index data” tool to activate indexing". The server refuses such a start too and leaves the index as it was, and a schedule that is on skips its due runs. A toolkit with no tools selected keeps all its tools.

**Schedule works from the Run view.** The Schedule switch and its settings work on an index's Run and Configuration views, for every toolkit type. The old tooltip pointed to a "Configuration" tab setting that does not exist; the only block left is an open History entry, and the tooltip now says so. See [Schedule re-indexing](/how-tos/indexing/schedule-indexing).
