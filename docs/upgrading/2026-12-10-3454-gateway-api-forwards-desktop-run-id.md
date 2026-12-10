# Gateway API edge: the desktop's run id reaches elitea-main (#3454, ADR-0058 E9)

**What changes.**

- The chart's HTTPRoute (`main.ingress.gatewayApi: true`) and the reviewed
  copy in `deploy/gateway-api/httproute.yaml` no longer remove
  `X-Elitea-Execution-Id`. The desktop app sends it with every model call of
  a local turn, and its assembler signature covers it.
- On those clusters a signed desktop local turn is now attested, as on every
  other edge, and its model spend is attributed to its run again. Before, no
  desktop request there was attested and per-run cost was lost.
- elitea-main still decides. It uses the run id only when the id names a live
  run of the same project and person, and for a desktop local turn also of the
  same device session. Any other value is dropped: the call goes on, is not
  attested, and its cost lands on no run. No new trust is given to the edge.

**Who is affected.** Clusters that publish elitea-main through the chart's
Gateway API route, or through their own copy of `httproute.yaml`. Plain
Ingress and compose deployments never removed the header and see no change.
Nothing changes in the database or the contract.

**What to do.**

- If you set `main.ingress.stripIdentityHeaders` yourself, for example with
  a list copied from an older chart, remove `X-Elitea-Execution-Id` from it.
  The chart now refuses to render a Gateway API route whose list names it (or
  the LLM gateway's hop marker `X-Elitea-Llm-Hop`), so `helm upgrade` fails
  with a message naming the header until you do.
- If you apply your own copy of `deploy/gateway-api/httproute.yaml`, or run
  another proxy in front of elitea-main, remove `X-Elitea-Execution-Id` from
  its header-removal list.
- Check: after the upgrade, elitea-main should no longer log "a signed desktop
  request arrived without a run id" for desktop users on that cluster.
