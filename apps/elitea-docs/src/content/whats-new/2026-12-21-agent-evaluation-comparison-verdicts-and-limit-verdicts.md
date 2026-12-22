---
date: 2026-12-21
order: 3
---

## Agent Evaluation: run comparison with verdicts, and one verdict per run limit

The scorecard's **Compared with the previous run** card now joins the two runs by dataset case (**Compared on M of N cases**) and shows Latency p50, Latency p95, Agent tokens, Agent cost and Tool calls, each with the value of this run, the reference value, the change in percent and a verdict: Better, Worse, Within noise, Unchanged or Not comparable. Latency changes within ±15% or 2 s count as noise; tokens, cost and tool calls count as noise within ±15%. A run that matched too few cases of the reference, or a figure that is missing or unknown (a cost with an unpriced call), says Not comparable instead of giving a verdict. A case that timed out only in this run is named and left out of latency, and the run gets a **Slower than reference** badge when it is slower or has such a case.

A new **Run limits** card gives each limit its own verdict, Over limit, Within or Unknown, with the used value or **K of N cases over**, and an **Over budget** badge that names every limit that is over. The run limits form now shows hints that follow the limits typed: a cost limit is an estimate and may not stop a run, a per-case limit ends only that case, and **Only report it** lets the run finish. A run that stopped at its run limit now reads **Run token limit reached** or **Run cost limit reached**. See [Agents](/menus/agents).
