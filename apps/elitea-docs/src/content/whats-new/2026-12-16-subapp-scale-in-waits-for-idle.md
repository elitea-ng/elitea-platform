---
date: 2026-12-16
---
## Long Inventory and DeepWiki runs are no longer stopped by scale-in

On deployments that autoscale Inventory and DeepWiki with KEDA on the invocation store, the service no longer removes a replica while an ingestion or a generation is running. Before, a long ingestion could end with "Service stopped while the invocation was running" when the service scaled down, and its work was lost. See [Scale-in waits until the fleet is idle](/deployment/scaling#scale-in-waits-until-the-fleet-is-idle).
