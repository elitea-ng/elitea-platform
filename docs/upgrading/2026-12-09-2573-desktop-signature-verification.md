# Gateway checks the desktop assembler signature (#2573, ADR-0058)

**What changes.**

- The LLM gateway now checks the signature that signed desktop builds put
  on each Local work model request (`X-Elitea-Assembler-Signature` over the
  device id, the run, the SHA-256 of the exact body and
  `X-Elitea-Part-Kinds`; see #2702).
- On a chat completion (`/llm/v1/chat/completions`) of a desktop session,
  elitea-main reads the device's registered public key from its own store
  (a found key cached for at most 60 seconds per session), checks the
  signature with it, and sends the key, the device id, the signature and
  the part kinds to the gateway beside the signed identity tuple. That tuple carries the new assembler value
  `desktop:<device id>`, signed under scheme `v3`.
- elitea-main drops any of the four desktop values a caller sent
  (`X-Elitea-Part-Kinds`, `X-Elitea-Assembler-Signature`,
  `X-Elitea-Assembler-Device`, `X-Elitea-Assembler-Key`) and sets them
  only for a request of the device's own native session with a run id
  and a registered key. A personal access token, a browser session, a
  mobile device or a worker never carries them.
- New gateway metric `gateway_assembler_signature_total{result}` (`ok`,
  `missing`, `invalid`, `no_key`).
- A verified desktop request is attested, never trusted. What that changes
  for security signals is in the upgrade note of #2703.

**Who is affected.** Deployments with signed desktop builds. Nothing changes
for any other client.

**What to do.**

- Upgrade every LLM gateway replica before elitea-main, as for any change
  of the signed identity tuple: a gateway of an older release does not know
  `desktop:` and handles such a request as the caller's text; a gateway
  older than the `v3` scheme refuses it with 403.
- Edges: the chart's strip list (`stripIdentityHeaders`) and
  `deploy/gateway-api/httproute.yaml` now also remove
  `X-Elitea-Assembler-Device` and `X-Elitea-Assembler-Key`. An edge of your
  own should remove them too. Do not remove `X-Elitea-Part-Kinds` or
  `X-Elitea-Assembler-Signature`: the desktop sends them.
- A deployment whose edge removes `X-Elitea-Execution-Id` (the chart's
  Gateway API route does, #3454) attests no desktop request; elitea-main
  logs a warning once when a signed desktop request arrives without a run
  id.
- To turn it off, set `ELITEA_GATEWAY_SIGN_ASSEMBLER=false` (chart value
  `main.runtime.modelService.signAssembler`): no assembler is signed, so no
  desktop request is attested.
- Details: `apps/elitea-docs/src/content/docs/admin/enterprise-controls/content-controls.mdx`
  (Desktop assembler key) and `apps/elitea-docs/src/content/docs/admin/llm-proxy.mdx`.
