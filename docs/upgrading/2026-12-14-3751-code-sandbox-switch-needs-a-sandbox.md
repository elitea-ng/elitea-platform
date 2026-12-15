# Agents: no Code sandbox switch is stored where the deployment has no sandbox (#3751)

**What changed.** On a deployment where `GET /elitea_core/runtime_capabilities`
reports `internal_tools.pyodide` as false (the Rust worker with no
`ELITEA_CODE_SANDBOX_LANGUAGES`), elitea-main now removes `pyodide` (the Code
sandbox switch, "Python sandbox" in the editor) from `meta.internal_tools`
when it writes an agent version: a version save, a create or new version, a
fork, an import, and a write by the Agent & Pipeline Builder. The editor
already refused to turn the switch on there; only requests that did not come
from it could store it. The answer to those requests is still 201 or 200; the
stored list simply lacks the name, so a client that reads the version back sees
it gone. No migration. The worker's run-time skip of the tool is unchanged.

**Who is affected.** API and import clients on a deployment without a code
sandbox. Deployments with a sandbox are unchanged.

**What to do.** Nothing on upgrade. Versions that already hold `pyodide` keep
it until they are next saved. To store the switch, give the deployment a code
sandbox (`worker.runtime.sandboxRuntimes`).
