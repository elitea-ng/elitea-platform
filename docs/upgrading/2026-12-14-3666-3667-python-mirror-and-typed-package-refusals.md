# Code packages: Python mirrors and typed package refusals (#3666, #3667)

**What changed.**

- **Python in `mirror` mode (#3666).** The `code_packages` Configuration
  section (Code Packages) has two new fields, `pyodide_registry` (Pyodide
  Mirror) and `pypi_registry` (PyPI Mirror), set together or not at all.
  `pyodide_registry` replaces the Pyodide 0.29.0 package distribution
  (`https://cdn.jsdelivr.net/pyodide/v0.29.0/full/`); `pypi_registry` is a
  PyPI simple index that replaces `https://pypi.org/simple/` and must serve
  its wheel files from its own host. Both are `https://<host>/<path>/` with
  the rules of the other mirror fields. With both set, Python Code nodes in
  `mirror` mode prepare from the mirrors only: the Python preparation job may
  reach only the two mirror hosts, and a wheel from any other host
  (`files.pythonhosted.org` included) fails preparation. Without them,
  `mirror` mode now refuses **every** Python Code node, with or without
  imports, on a worker with Python preparation, which is every Python node
  that worker runs (`runtime.code_package_not_allowed`, worker log
  `reason=python_mirror_not_set`): Python
  preparation always loads its own tooling (`micropip`, `packaging`) from
  the Pyodide distribution, which in `mirror` mode only a mirror may serve.
  Earlier, a Python node without `import` was sent to the public Pyodide
  CDN, which the `mirror` NetworkPolicy blocks. A save that writes one of the
  two and leaves only one set is refused; a half pair already stored is
  not used and does not block saves of other fields.
- **Typed refusals from preparation (#3667).** A package refused inside a
  preparation job (a Python requirement or resolved package, a transitive
  JavaScript package or a transitive crate outside the allowlist) now stops
  the pipeline with the allowlist message
  (`runtime.code_package_not_allowed`), as a refusal by the worker does. An
  author package lock mismatch, in any language, now stops it with the new
  `runtime.code_package_lock_mismatch` ("The Code node did not run because a
  package it resolves differs from the integrity its package lock pins.").
  Both used to show the generic Code preparation error. The worker logs
  `pipeline.code_package_not_allowed` (`reason=preparer_refused`) and the new
  `pipeline.code_package_lock_mismatch`. The sandbox supervisor's preparation
  job records the new failure codes `sandbox.preparation_package_not_allowed`
  and `sandbox.preparation_lock_mismatch` where it recorded
  `sandbox.preparation_failed`.
- **Proto.** `WorkerCodePackagesV1` fields 14 (`pyodide_registry`) and 15
  (`pypi_registry`).

**What you do.**

- Nothing, unless you want Python mirrors or rely on the old codes: the
  default mode stays `open`.
- If you run `mirror` mode with Python Code nodes: the Python mirror fields
  exist only in the new Main, and the new worker refuses those nodes until
  both are saved. Upgrade the worker and Main in the same rollout, then save
  **Code Packages** with both Python mirrors straight away; Python Code
  nodes are refused in between. To avoid that window, switch the mode to
  `allowlist` before the rollout and back to `mirror` once the mirrors are
  saved. (On Kubernetes, these nodes already failed in `mirror` mode before
  this release: the NetworkPolicy blocked the public Pyodide CDN.)
- Roll out in this order: the code-runner and preparer images, then the
  worker and sandbox supervisor, then Main. An earlier worker refuses a
  command whose only mirrors are the Python ones; an earlier Python
  preparation job refuses a request that carries mirrors. An earlier Main
  shows the generic Code error for the lock mismatch (the worker falls back
  to it).
- To use Python mirrors: on Kubernetes, add both mirror hosts' addresses to
  `sandboxKubernetes.preparation.mirrorCidrs` (with `registryMode: mirror`),
  then save **Code Packages** with both Python fields. On Docker, the
  preparation network must reach both mirror hosts.
- Alerts or dashboards that match `sandbox.preparation_failed` or
  `pipeline.code_preparation_failed` for package refusals should also match
  the new codes above.
