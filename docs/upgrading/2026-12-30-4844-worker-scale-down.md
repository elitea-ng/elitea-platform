# Worker: slower scale-down and no node packing by the cluster autoscaler (#4844)

**What changed.** The chart gives the agent worker's autoscaler a scale-down policy: per 60 seconds, at most 1 pod and at most 25 percent of the fleet, whichever is fewer. The worker pod now carries `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`. New values: `worker.autoscaling.scaleDownMaxPods`, `scaleDownMaxPercent`, `scaleDownPeriodSeconds` and `worker.safeToEvict`.

**Who is affected.** Installations that autoscale the worker. A fleet that used to drop many pods at once after a busy period now needs several minutes to come back to its floor. A cluster autoscaler no longer removes a node only because a worker pod could be moved off it, so some nodes can stay up longer.

**What to do.** Nothing. With the default a large fleet shrinks by one pod a minute (a fleet of 40 needs most of an hour to go back to its floor); raise `worker.autoscaling.scaleDownMaxPods` (and `scaleDownMaxPercent`, the stricter of the two applies) to let it shrink faster. To go back to the earlier behaviour, set `worker.autoscaling.scaleDownMaxPods` and `scaleDownMaxPercent` high (100 percent) and `worker.safeToEvict: true`.
