# Sandbox signals: kills, policy kills, peer refusals and the material alert (#2380, #2381, ADR-0058)

**What changes.**

- The worker reports a sandbox job's memory, time or step-limit kill as
  `sandbox.resource_kill` (severity `info`, labels `kind:memory`,
  `kind:time` or `kind:steps` and the job's purpose) at the code tool, the
  pipeline Code node and the skill script tool, and a job the sandbox killed
  for a forbidden system call as `sandbox.violation` (severity `high`,
  `reason:policy_kill`, worker confidence `low`: a program can end itself
  with SIGSYS) at the code tool and the pipeline Code node; a skill script's
  receipt does not carry the signal yet. What the run and the model see is
  unchanged.
- The code runner's receipt gains an optional `signal` field for a program
  that a signal ended; the supervisor reads SIGSYS (and a Kubernetes exit code
  159) as the new failure code `sandbox.policy_kill`. The default seccomp
  profile returns an error instead of killing, so nothing is detected under
  it; only a kill-action profile or a runtime that kills gives the signal.
- The sandbox supervisor reports a caller whose certificate names no
  supported workload identity as `sandbox.violation` (`reason:peer_identity`)
  to elitea-main's `SecuritySignalService` on the platform listener, with its
  own client certificate. A caller that fails the TLS handshake is not
  reported.
- New Helm values under `sandboxKubernetes.supervisor`:
  - `signalReport` (default **off**; needs cert-manager and `main.runtime`): a
    cert-manager Certificate `elitea-sandbox-supervisor-signal-client-tls` on
    the runtime CA (one DNS SAN `elitea-sandbox-supervisor`), the identity
    `dns:elitea-sandbox-supervisor` added to elitea-main's
    `ELITEA_SECURITY_SIGNAL_CLIENTS`, the certificate projected into the
    supervisor's material, the `ELITEA_SANDBOX_SIGNAL_REPORT_*` variables on
    the supervisor, and the supervisor pods admitted on elitea-main's
    platform port.
  - `alerts.prometheusRule` (default on): the PrometheusRule
    `elitea-sandbox-supervisor` with `EliteaSandboxMaterialPreparationFailing`,
    which fires when the `prepare-material` init container restarts or is in
    `CrashLoopBackOff`. It reads kube-state-metrics, which the chart does not
    install. A failed material check is no longer described as a
    `sandbox.violation`: the supervisor never starts, so it can raise none.
- The `prepare-material` init container sets
  `terminationMessagePolicy: FallbackToLogsOnError`, so `kubectl describe`
  shows its fault code.
- The signal taxonomy is 1.19.0: `sandbox.violation` is retitled "Sandbox
  peer identity refusal or policy kill".
- The standalone sandbox overlay (`deploy/docker-compose.sandbox.yml`) adds
  `dns:elitea-sandbox-supervisor` to elitea-main's
  `ELITEA_SECURITY_SIGNAL_CLIENTS` and passes the
  `ELITEA_SANDBOX_SIGNAL_REPORT_*` variables (empty: no reports) to the
  supervisor; `deploy/scripts/sandbox-compose-material.sh` issues the
  supervisor's client certificate and prints the values.

**Who is affected.** Deployments that run the Kubernetes sandbox supervisor
(`sandboxKubernetes.supervisor.enabled`) or the compose sandbox overlay. No
migration, no API change.

**What to do.**

- Roll elitea-main first: an older elitea-main does not admit the supervisor
  on its report service, and the supervisor drops (and logs) those reports
  until it does.
- Roll the code runner image and the worker together: the policy-kill
  recognition needs both.
- To get the supervisor's peer refusal reports, set
  `sandboxKubernetes.supervisor.signalReport.enabled: true` where
  cert-manager issues from the runtime CA (the chart's runtime issuer, or
  `signalReport.issuerRef` backed by the runtime CA). Left off, nothing
  changes for the supervisor.
- For the material alert, run kube-state-metrics in the cluster, or turn the
  rule off with `sandboxKubernetes.supervisor.alerts.prometheusRule.enabled:
  false`.
- Compose: rerun `deploy/scripts/sandbox-compose-material.sh` and export the
  printed `ELITEA_SANDBOX_SIGNAL_REPORT_*` values to turn reporting on.
- If you build alert rules or export filters on the `sandbox.violation`
  title, use the type, not the title.
