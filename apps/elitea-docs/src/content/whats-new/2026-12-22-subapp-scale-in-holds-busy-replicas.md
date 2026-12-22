---
date: 2026-12-22
order: 2
---

## DeepWiki and Inventory: a busy replica is no longer scaled in

With the Prometheus autoscaling source, the fleet now keeps every replica that admits work while any run is going, so scaling in cannot cancel a long ingestion or wiki generation. With the CPU source, the fleet scales out only unless the operator sets `cpuScaleIn`. See [Scaling](/deployment/scaling#scale-in-waits-until-the-fleet-is-idle).
