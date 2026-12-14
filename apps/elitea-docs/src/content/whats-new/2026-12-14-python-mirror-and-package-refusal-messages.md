---
date: 2026-12-14
---
## Python packages from your mirrors, and clearer package refusals

**Python Code nodes in Mirror mode.** **Configuration › Code Packages** has two new fields, **Pyodide Mirror** and **PyPI Mirror**. Set both, and Python Code nodes in Mirror mode prepare their packages from your mirrors only, never from the public Pyodide CDN or PyPI. Without them, Mirror mode now refuses every Python Code node, since Python preparation itself needs the Pyodide distribution. See [Configuration: Registry mirrors](/deployment/configuration#registry-mirrors).

**The editor says why a package was refused.** When preparation refuses a package outside your allowlist, the pipeline now shows the allowlist message instead of the generic preparation error. When a package no longer matches the node's **Package lock**, it says so: "The Code node did not run because a package it resolves differs from the integrity its package lock pins."
