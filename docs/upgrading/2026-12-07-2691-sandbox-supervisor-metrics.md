# Chart: the sandbox supervisor can serve Prometheus metrics (#2691, ADR-0058)

**What changes.**

- The sandbox supervisor can serve `GET /metrics` (the Prometheus text
  format) on a plain-HTTP listener of its own, through the new supervisor
  setting `ELITEA_SUPERVISOR_METRICS_ADDR` (unset: no listener, nothing
  bound). The series: profile requests by profile kind and gRPC code, active
  sandboxes by profile kind, sandbox start duration, start failures by
  reason, and the process start time. No series carries a user, project,
  run, execution, tenant, agent, session or job label. The mutual-TLS
  profile ports are unchanged.
- New keys: `sandboxKubernetes.supervisor.metrics.enabled` (default
  `true`) and `sandboxKubernetes.supervisor.metrics.port` (default `9465`,
  1024 to 65535, and different from every profile port).
- With the switch on, the supervisor Deployment gains a `metrics` container
  port and the `ELITEA_POD_IP` / `ELITEA_SUPERVISOR_METRICS_ADDR`
  variables, and its NetworkPolicy admits that port from
  `networkPolicies.metricsFrom` and nothing else.

**Who is affected.** Every deployment that runs the Kubernetes sandbox
supervisor (`sandboxKubernetes.supervisor.enabled: true`): the switch is on
by default, so the upgrade adds the `metrics` port and the two variables to
the supervisor Deployment, which rolls the supervisor pod once. Metrics that
are off would look like a healthy, quiet supervisor. Nothing can scrape the
port until `networkPolicies.metricsFrom` names your Prometheus.

**What to do.**

- To keep the supervisor without a metrics listener, set
  `sandboxKubernetes.supervisor.metrics.enabled: false`.
- To scrape it, add your Prometheus to `networkPolicies.metricsFrom` (the same list that
  admits it to the worker's metrics port) and point a scrape job at the
  `metrics` port of the supervisor pod. A chart PodMonitor follows in a
  later release.
