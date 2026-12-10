# Worker toolkit egress through the egress proxy (#2989)

**What changes.**

- With `worker.networkPolicy.mode: proxy`, the worker's toolkit, OpenAPI
  and remote MCP traffic to public hosts goes through the egress proxy.
  Before, the worker's clients connected directly, so in this mode they
  reached only private and extra destinations.
- elitea-main reads `ELITEA_WORKER_EGRESS_PROXY` (`true` or `false`; empty
  is `false`; any other value stops the start). When it is `true`, a worker
  claim that asks for it gets the proxy's address and a run token for the
  command's signed egress policy. `true` needs `ELITEA_EGRESS_PROXY_URL` and
  `ELITEA_EGRESS_TOKEN_SIGNING_KEY_FILE`; without them elitea-main does not
  start.
- The worker reads `ELITEA_WORKER_EGRESS_PROXY` (`true`/`false`, also `1`,
  `yes`, `on` and `0`, `no`, `off`; any other value stops the start).
- The chart sets the variable on both in mode `proxy`, and the egress
  proxy's NetworkPolicy admits the worker pods on its port.
- A new optional field on the claim receipt (`ClaimReceiptV1.egress_proxy`,
  field 21) and a new claim capability, `runtime.worker_egress_proxy.v1`.

No migration. No stored data changes.

**Who is affected.** Only installs with `worker.networkPolicy.mode: proxy`.
Mode `public` (the default) renders as before; the worker gets
`ELITEA_WORKER_EGRESS_PROXY: "false"`.

**What to do.** Nothing for mode `public`. For mode `proxy`:

1. Upgrade elitea-main and the worker together. The order does not matter:
   a worker that does not ask for a route gets none, and a Main that does
   not know the capability sends none. Until both run the new version,
   public toolkit traffic is refused at the network, as before.
2. Check that the egress proxy has a signing key
   (`egressProxy.signingKey.existingSecret`).
3. A project allowlist with more than 128 hosts gets a token that admits
   every public host; the worker's own check is then the only host check.
   Keep allowlists under that size if you want the proxy to check them too.
