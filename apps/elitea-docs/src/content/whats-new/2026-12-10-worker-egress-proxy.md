---
date: 2026-12-10
---
## Worker toolkits use the egress proxy

**Toolkit traffic goes through the egress proxy in proxy mode.** With `worker.networkPolicy.mode: proxy`, the worker's toolkit, OpenAPI and remote MCP calls to public hosts now go through the bundled egress proxy. Each claim gets a run token that admits only the hosts of the run's egress policy. Before, toolkits in this mode could reach only private hosts. The worker still checks every host and address itself first, and private hosts still connect directly. See [Worker egress through the proxy](/deployment/helm-install#worker-egress-through-the-proxy).
