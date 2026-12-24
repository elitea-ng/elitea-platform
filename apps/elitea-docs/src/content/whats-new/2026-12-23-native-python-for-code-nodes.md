---
date: 2026-12-23
---

## Native Python for Code nodes (opt-in, Kubernetes)

An administrator can run Python Code nodes and agent `run_code` on native CPython 3.12 instead of Pyodide. It starts faster, runs packages with compiled parts, and works with a PyPI mirror alone. It is off by default, and the protection around the code is different: see [Native Python](/deployment/configuration#native-python-opt-in) before you turn it on.
