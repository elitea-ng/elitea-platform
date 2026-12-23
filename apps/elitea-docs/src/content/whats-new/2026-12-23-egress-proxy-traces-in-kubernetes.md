---
date: 2026-12-23
---

## The egress proxy sends its traces in Kubernetes

In the Kubernetes chart, the egress proxy now gets the address of the bundled collector, and its client certificate when collector mTLS is on. Its traces arrive in the collector, as they do in the compose stack. The network policies now let the proxy reach the collector, with or without mTLS. If you run no collector, the proxy sends no traces.
