# DeepWiki and Inventory: scale-in no longer deletes a busy replica with the Prometheus or CPU source (#3906)

**What changed.** Follow-up to #3904, which fixed the `keda-postgresql` source only.

- **`autoscaling.source: keda-prometheus`** (which `auto` picks first when Prometheus is configured): each replica now publishes `elitea_subapp_replica_admitting` (1 while it admits work, 0 once it drains) on its admin `/metrics`. While any invocation of the application runs, the trigger's query reports at least the replicas that admit work (those that publish `elitea_subapp_invocation_slots`, less those whose admitting gauge is 0, so an older host image is still counted) times `MAX_PARALLEL_WORKERS`, so the autoscaler never asks for fewer replicas than are running. Idle, it reports the plain demand and the fleet scales in after `autoscaling.cooldownSeconds`. Scale-out is unchanged.
- **`autoscaling.source: cpu`** (also what `auto` picks with neither KEDA nor Prometheus): CPU cannot tell a busy replica from an idle one, so the HPA of DeepWiki and Inventory now only scales out (`behavior.scaleDown.selectPolicy: Disabled`).

**Who is affected.**

- Installs on `keda-prometheus`: the fleet keeps all replicas while a run is going, and idle ones go after the cooldown. A custom `autoscaling.prometheus.query` replaces the whole query and is not changed: add the same floor to it, or remove it.
- Installs on `cpu`, including the defaults without KEDA: the fleet no longer shrinks by itself after a burst of runs. It stays at its largest size until a rollout or until you lower `autoscaling.maxReplicas`.

**What to do.**

- Nothing to keep the safe behaviour.
- On `cpu`, if idle replicas cost too much and your drain is longer than your longest run (`ELITEA_<APP>_DRAIN_TIMEOUT_SECONDS` and `terminationGracePeriodSeconds`), set `deepwiki.autoscaling.cpuScaleIn: true` or `inventory.autoscaling.cpuScaleIn: true`. Or move to `keda-postgresql` or `keda-prometheus`, which protect a running invocation.
- Make sure Prometheus scrapes the host's admin `/metrics` (the chart already requires this for `keda-prometheus`).

See the docs page Deployment > Scaling, "Scale-in waits until the fleet is idle".
