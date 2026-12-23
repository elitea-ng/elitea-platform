---
date: 2026-12-22
---

## Agent evaluation scores Code dimensions

A dimension that allows only the **Code** engine is now scored by its Python validation code. The code runs once per case in the platform's code sandbox and sees `input`, `output` and `expected_output`; it sets `result` to a number on the dimension's scale, or to `True` or `False`. The run form offers the dimension, and the scorecard, targets, comparison and Excel export treat its score like any other. A result that is missing, not a number, not finite or outside the scale is an error of that case with the reason, and the other dimensions still score. On a deployment with no code sandbox, the run form says why the dimension is not offered.
