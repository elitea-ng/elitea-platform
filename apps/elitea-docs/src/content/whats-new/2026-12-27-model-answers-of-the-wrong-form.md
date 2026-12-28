---
date: 2026-12-27
---

## Inventory and DeepWiki no longer lose content silently when a model answers in the wrong form

A model sometimes answers with JSON of the wrong form, for example a copy of the schema instead of a list of entities. Before, Inventory accepted such an answer and could add an entity called "unnamed", or nothing at all, and DeepWiki fell back to one page without a word.

Now the answer is checked. Inventory asks again, within the same number of attempts as for an answer that is not JSON. A list wrapped in an object is read when that is clear, and an empty list is still an answer. When every attempt fails, no entity is made up. The run counts the answers it left out: an Inventory run that completed shows "Model answers left out: N" in its warning, and the run result has `unreadable_answers`. A DeepWiki run says in its step log when the structure fell back to one page, Overview, and when some sections or pages kept a default name.

A fenced answer also no longer ends early when three backticks appear inside a text value.
