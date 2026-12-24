# Code: opt-in native Python, one setting for both sides (#4631)

**What changed.** `sandboxKubernetes.code.pythonRuntime` (`pyodide` by default, or `cpython`) runs Python Code nodes and
agent `run_code` on native CPython 3.12. With `cpython` the chart renders the Code supervisor with `python-native-v1`
and the Python preparation supervisor with `python-native-preparation-v1`, and writes the same two revisions into the
Worker's Python entry in `worker.runtime.sandboxRuntimes`. `mirror` mode for native Python needs `pypi_registry` and no
`pyodide_registry`.

**Who is affected.** Nobody who keeps the default: `pyodide` renders exactly what it did before. Docker Compose and the
native install have no switch and stay on Pyodide.

**What to do to turn it on.**

1. Upgrade the Worker, elitea-main and the code runner images first, with `pythonRuntime: pyodide`. An older Worker
   refuses a mirror policy without `pyodide_registry`.
2. Set `podPidsLimit` in the kubelet configuration of the nodes that run Code pods (128 matches Docker). Kubernetes has
   no process limit per pod in its API.
3. Set `pythonRuntime: cpython` and upgrade the release. If you wrote a `policy_revision` in the Worker's Python
   entry, or in the `deno` or `preparation.python` profile, that is neither empty nor the default nor the native
   revision, the render stops and names both values: remove it or set the native one.

Native Python has no Deno permission layer. The container, the no-network policy and the runtime class are what protect
the node. See [Native Python](/deployment/configuration#native-python-opt-in).

**Going back.** Set `pythonRuntime: pyodide` and upgrade. Affected nodes prepare again on their next run. Nothing in the
database changes.
