# Chart: elitea-vector and the engine sidecars serve Prometheus metrics (#2444, ADR-0058)

**What changes.**

- elitea-vector serves `GET /metrics` on its existing health port
  (`vector.healthPort`, default `9471`) beside `/healthz` and `/readyz`:
  gRPC calls, errors and duration per RPC, calls in flight, Qdrant call
  duration and errors by operation, and the readiness state as a gauge. No
  new port and no new setting. Its NetworkPolicy admits
  `networkPolicies.metricsFrom` to that port, beside
  `networkPolicies.probeFrom`.
- The DeepWiki and Inventory engine sidecars serve `GET /metrics` on the pod
  address, port `<provider>.engine.metrics.port` (default `9464`), through
  the new engine setting `ELITEA_ENGINE_METRICS_ADDR` (unset: no listener):
  engine calls, errors and duration per RPC, calls in flight, model calls by
  operation and outcome, and the container's memory limit, use and OOM
  kills. The engine container gains an `engine-metrics` port and the
  `ELITEA_POD_IP` / `ELITEA_ENGINE_METRICS_ADDR` variables, so the DeepWiki
  and Inventory pods roll on upgrade.
- The provider NetworkPolicy admits the engine port from
  `networkPolicies.metricsFrom` and nothing else. With `metricsFrom` empty
  (the default) no rule is added and nothing can reach the port.
- New keys: `deepwiki.engine.metrics.enabled` and
  `inventory.engine.metrics.enabled` (default `true`),
  `deepwiki.engine.metrics.port` and `inventory.engine.metrics.port` (1 to
  65535; the render refuses the host's `admin.port` or `platformGrpc.port`).
- No series carries a space, collection, project, repository, document,
  model or user label.

**Who is affected.** Installs with DeepWiki or Inventory on: one rollout of
those pods on upgrade. elitea-vector rolls with its new image as usual.
Nothing scrapes the new routes until you allow a scraper.

**What to do.**

- To scrape them, add your Prometheus to `networkPolicies.metricsFrom` and
  point a PodMonitor or scrape job at the `health` port of the elitea-vector
  pods and the `engine-metrics` port of the DeepWiki and Inventory pods. A
  chart PodMonitor follows in a later release.
- If you set `deepwiki.admin.port`, `deepwiki.platformGrpc.port` or the
  Inventory equivalents to `9464`, move the engine port
  (`<provider>.engine.metrics.port`) or the render refuses.
- To keep the engine port closed, set `<provider>.engine.metrics.enabled:
  false`.
