# Signed assembler in the gateway identity: upgrade the gateway first (#2567, ADR-0058)

**What changes.**

- elitea-main now signs who built a model request (the **assembler**) into
  the identity it sends the LLM gateway, under a new signature scheme `v3`:
  `worker` for the agent worker, `engine:<sub-application>` for a DeepWiki or
  Inventory engine. Elitea takes it from the verified client certificate of
  its platform listener and the verified callback token, never from a header
  (an inbound `X-Elitea-Assembler` is removed at the edge and before signing).
- Every other request (the browser, the SDK, personal access tokens, the
  desktop, in-process calls) is signed exactly as before (`v1` or `v2`).
- The gateway accepts `v1`, `v2` and `v3`. It trusts `worker` and the engines
  in `GATEWAY_FIRST_PARTY_ENGINES`. Nothing acts on the assembler yet: a later
  release honours untrusted-content envelopes only from a trusted assembler
  (#2347).
- New settings, rendered by the chart:
  - elitea-main `ELITEA_MODEL_SERVICE_WORKER_IDENTITY`
    (`main.runtime.modelService.workerIdentity`, default: the worker's
    `worker.runtimeSession.expectedIdentity` when `worker.enabled`);
  - elitea-main `ELITEA_MODEL_SERVICE_ENGINE_IDENTITY`
    (`main.runtime.modelService.engineIdentity`, default:
    `dns:elitea-subapp-callback` when a DeepWiki or Inventory engine makes
    model calls);
  - gateway `GATEWAY_FIRST_PARTY_ENGINES`
    (`llmGateway.env.GATEWAY_FIRST_PARTY_ENGINES`, default
    `deepwiki,inventory`).
  The Docker Compose standalone stack sets the two elitea-main settings.
- The edge strip lists (`main.ingress` HTTPRoute, `deploy/gateway-api`) also
  remove `X-Elitea-Assembler`.

**Upgrade order: the LLM gateway first, then elitea-main.**

1. Roll out the new LLM gateway and wait until every gateway replica runs it.
2. Then roll out elitea-main.

The chart does not order the two Deployments within one release. In a single
`helm upgrade`, or one Argo CD sync, both roll at the same time. With Argo CD,
give the gateway's resources an earlier sync wave than elitea-main's
(`argocd.argoproj.io/sync-wave`), or upgrade in two steps: first with
elitea-main's image tag pinned to the old version, then with the new one.

**If elitea-main is upgraded first.** An old gateway does not know the `v3`
scheme and refuses every request signed with it with `403 invalid identity
signature`. That means every model call from the agent worker and from the
DeepWiki and Inventory engines: every agent run, wiki generation and
inventory investigation fails until the gateway is upgraded. Direct `/llm`
calls (the SDK, personal access tokens, the desktop's local loop) are signed
as before and keep working.
The cure is to upgrade the gateway: no data is lost, and failed runs can be
started again. Downgrading elitea-main also ends the refusals.

**What to do.**

- Upgrade in the order above.
- If your callback client certificate was minted with a SAN other than
  `elitea-subapp-callback` (and admitted through
  `main.runtime.modelService.extraClients`), set
  `main.runtime.modelService.engineIdentity` to that identity. Otherwise the
  engines' calls carry no assembler (they are still served).
- If you run your own engine and want the gateway to trust it, add its
  sub-application id to `GATEWAY_FIRST_PARTY_ENGINES`. An engine that is not
  in the list is served as before, as an untrusted assembler.
