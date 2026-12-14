---
date: 2026-12-14
---
## Long runs keep their egress proxy token

**The worker's egress proxy token is re-issued on lease renewal.** With `worker.networkPolicy.mode: proxy`, a run's token used to live only until the command's deadline, so a long unattended run lost its public toolkit traffic after that. elitea-main now re-issues the token while the run keeps its lease. The new token has the same run, project and egress policy as the first one, and a stopped or finished run gets none. See [Worker egress through the proxy](/deployment/helm-install#worker-egress-through-the-proxy).
