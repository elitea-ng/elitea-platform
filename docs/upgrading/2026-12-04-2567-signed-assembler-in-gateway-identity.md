# Signed assembler in the gateway identity: off until every gateway is upgraded (#2567, ADR-0058)

**What changes.**

- elitea-main can sign who built a model request (the **assembler**) into
  the identity it sends the LLM gateway, under a new signature scheme `v3`:
  `worker` for the agent worker, `engine:<sub-application>` for a DeepWiki or
  Inventory engine. Elitea takes it from the verified client certificate of
  its platform listener and the verified callback token, never from a header
  (an inbound `X-Elitea-Assembler` is removed at the edge and before signing).
- **The signing is off by default in this release**
  (`ELITEA_GATEWAY_SIGN_ASSEMBLER`, chart value
  `main.runtime.modelService.signAssembler: false`). While it is off, every
  request is signed exactly as before (`v1` or `v2`).
- The new gateway accepts `v1`, `v2` and `v3`. It trusts `worker` and the
  engines in `GATEWAY_FIRST_PARTY_ENGINES`; another engine is served as
  before, as an untrusted assembler.
- **Nothing acts on the assembler yet.** A later release (#2347) honours
  untrusted-content envelopes only from a trusted assembler, and turns the
  signing on by default.
- New settings, rendered by the chart:
  - elitea-main `ELITEA_GATEWAY_SIGN_ASSEMBLER`
    (`main.runtime.modelService.signAssembler`, default `false`; only
    `true` or `false`);
  - elitea-main `ELITEA_MODEL_SERVICE_WORKER_IDENTITY`
    (`main.runtime.modelService.workerIdentity`, default: the worker's
    `worker.runtimeSession.expectedIdentity` when `worker.enabled`);
  - elitea-main `ELITEA_MODEL_SERVICE_ENGINE_IDENTITY`
    (`main.runtime.modelService.engineIdentity`, default:
    `dns:elitea-subapp-callback` when a DeepWiki or Inventory engine makes
    model calls);
  - gateway `GATEWAY_FIRST_PARTY_ENGINES`
    (`llmGateway.env.GATEWAY_FIRST_PARTY_ENGINES`, default
    `deepwiki,inventory`; an empty value trusts no engine, and a malformed
    entry stops the gateway at startup).
- An explicit `workerIdentity` or `engineIdentity` must also be admitted to
  the model service (`main.runtime.modelService.extraClients` or the derived
  list); the chart refuses to render otherwise.
- The Docker Compose and native standalone-full stacks turn the signing on,
  because they always start the gateway and elitea-main from the same build.
- The edge strip lists (`main.ingress` HTTPRoute, `deploy/gateway-api`) also
  remove `X-Elitea-Assembler`.

**Rollout: two steps.**

1. Upgrade everything to this release, in any order. With the signing off,
   an old gateway and a new elitea-main work together, and so do a new
   gateway and an old elitea-main.
2. When every LLM gateway replica runs this release, turn the signing on:
   `main.runtime.modelService.signAssembler: true` (or
   `ELITEA_GATEWAY_SIGN_ASSEMBLER=true`), and roll out elitea-main again.

**If the signing is turned on too early.** A gateway older than this
release does not know the `v3` scheme. It refuses every request signed with
it with `403 invalid identity signature`. That covers every model call from
the agent worker and from the DeepWiki and Inventory engines, so agent runs,
wiki generation and inventory investigations fail until every gateway
replica is upgraded. Direct `/llm` calls (the SDK, personal access tokens,
the desktop's local loop) are signed as before and keep working. To recover,
upgrade the gateway or turn the signing off again. No data is lost, and
failed runs can be started again.

**What to do.**

- Follow the two steps above. Turning the signing on has no visible effect in
  this release.
- If your callback client certificate was minted with a SAN other than
  `elitea-subapp-callback`, set `main.runtime.modelService.engineIdentity` to
  that identity and admit it through `main.runtime.modelService.extraClients`.
  Otherwise the engines' calls carry no assembler (they are still served).
- If you run your own engine and want the gateway to trust it, add its
  sub-application id to `GATEWAY_FIRST_PARTY_ENGINES`.
