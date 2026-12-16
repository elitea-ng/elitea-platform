# DeepWiki and Inventory: KEDA scale-in waits until no invocation is running (#3904)

**What changed.** With `deepwiki.autoscaling.source` or
`inventory.autoscaling.source` resolving to `keda-postgresql` (the default
`auto` picks it when KEDA is installed and Prometheus is not configured), the
ScaledObject's query no longer lets the fleet shrink while work is running.
While any invocation of that application is unfinished, the query reports at
least the number of live replicas that admit work (`host_replicas` rows with
a heartbeat in the last 30 seconds) times `MAX_PARALLEL_WORKERS`, so the
autoscaler never asks for fewer replicas than are running. When nothing is
unfinished it reports the plain count, as before. Scale-out is unchanged.

Before, a scale-in could delete the pod that ran a long Inventory ingestion or
DeepWiki generation (Kubernetes deletes the newest pod, not the idle one). The
pod's drain then cancelled the run with "Service stopped while the invocation
was running", and an ingestion lost all its work.

**Who is affected.** Installs that autoscale DeepWiki or Inventory with KEDA
on the invocation store. Installs on `keda-prometheus` or `cpu` see no change;
they can still scale in a busy replica.

**What to do.**

- Expect idle replicas to linger: a fleet that grew for a burst of runs keeps
  every replica until the last run of that application ends, then scales in
  after `autoscaling.cooldownSeconds`. Lower `autoscaling.maxReplicas` if the
  extra capacity costs too much.
- Rollouts, node drains and node-pool upgrades still end a pod, so keep
  `ELITEA_INVENTORY_DRAIN_TIMEOUT_SECONDS` / `ELITEA_DEEPWIKI_DRAIN_TIMEOUT_SECONDS`
  and `terminationGracePeriodSeconds` above your longest run (3600 / 3630 by
  default).
- On `keda-prometheus` or `cpu`, set the drain above your longest run, or
  `minReplicas` equal to `maxReplicas` while long runs are expected.

See the docs page Deployment > Scaling, "Scale-in waits until the fleet is idle".
