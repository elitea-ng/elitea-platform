---
date: 2026-12-23
---

## The pipeline editor says why a run would be refused

When a saved pipeline holds something a run refuses, such as an `input` or `output` that is not declared in `state`, the flow editor now shows the reason in an alert above the canvas, with a **Show node** button when it names a node, and **Test Pipeline** says why it cannot start. Before, you learned it only when a run ended with a general error. Saving a draft is never blocked.
