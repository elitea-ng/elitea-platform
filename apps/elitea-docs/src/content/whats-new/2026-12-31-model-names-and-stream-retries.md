---
date: 2026-12-31
---
## A model that is never used says so, a refused model call shows its reason, and waits that follow a server's answer are spread out

When two models carry the same name, only one is used. The AI providers page now writes a short line under the model that is not used and names the model that holds its name, and says when that model is the platform's. If the gateway does not answer, for example during an update, the list shows no line, as before.

A wiki build or a question to a wiki that is stopped by a limit now shows the sentence for that limit, the same sentences as in the chat: a member limit, a project limit, or a provider limit, or a refused key. The build stops asking at the first refusal and keeps the pages it had written; if the source already has a published wiki, that wiki is kept as it was and the stopped build says so. A refusal of the platform's own connection to the model service is asked again after a pause and ends only at the third in a row, and a question whose search-vector model alone is refused is still answered, by word search, with a note in its steps.

A client that is told to wait, for example after a "too many requests" answer, now waits at least that long plus a random extra time. Before, every client that was told "7 seconds" came back at second 7, together. A chat whose live connection is refused for a longer time shows "Connection interrupted" with **Retry**, and Retry opens the connection again at once.

For operators: the new chart value `subapps.pinNodes` (off by default) stops the cluster autoscaler from moving DeepWiki and Inventory pods to pack nodes, and the scaling guide now states the ceiling of one team's governed credential use, about 400 redemptions per second per team on one measured machine, and its metric.

The GKE example values (`values-gke.yaml`) now size the web pods: 200m CPU and 128Mi of memory each, 4 to 12 pods, a readiness and a liveness timeout of 3 seconds and a 10-second drain. These are estimates until the load test confirms them, and the file now reserves 5 vCPU and 10 GiB. The default chart is unchanged.
