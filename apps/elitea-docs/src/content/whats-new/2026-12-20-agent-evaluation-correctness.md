---
date: 2026-12-20
---
## Agent Evaluation scores and limits you can trust

- **The overall score uses the dimension weights.** A run started now scores each case by the weighted mean of its dimensions, and the overall score is the mean of the cases. The scorecard says which rule applied. Runs started before keep their stored score and say so.
- **Each result names its dimension and says Met or Missed.** The scorecard also lists every dimension with its average, target and how many results met it.
- **The token limit counts the agent only.** The judge's tokens no longer stop a run early at a figure no card shows.
- **A cost limit says when it cannot be checked.** A model call with no catalogue price no longer counts as $0: the run says "Cost limit not checked".
- **A run is refused when the project's budget is used up.** The start answers 402 with the budget as the reason, and a run that meets the budget part-way stops with the same reason instead of ending "No score".
- **A case that ends at its time or step limit reads that way.** It no longer reads as an error that cancelled the run.
- **A scheduled re-evaluation says it was scheduled**, and a gate failure names its dimensions. A Code-only dimension says why it is not scored. See [Evaluation](/menus/agents#evaluation).
