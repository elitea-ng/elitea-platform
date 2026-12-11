# LLM gateway takes provider secrets from elitea-main (#2974, #3502)

**What changes.**

- The LLM gateway reads no project vault. It asks elitea-main's
  `ProviderCredentialService` (platform listener, port 9446, from #2973) for
  the secrets of the provider credential rows it selected for a call, in one
  batched call, and for guardrail adapter secrets. The gateway forwards the
  call's credential grant unchanged. There is no other secret source.
- The gateway ignores `SECRETS_MASTER_KEY` and
  `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS`. When `SECRETS_MASTER_KEY` is still
  set, it logs one warning at start-up that the variable is ignored (never
  the value). #2975 removes the chart and compose values and then refuses
  the variable.
- The gateway has a runtime-CA client certificate, SAN
  `elitea-llm-gateway`:
  - The chart issues it with cert-manager from the runtime CA
    (`<gateway>-credential-client`, Secret
    `llmGateway.credentialClient.secretName`, default
    `elitea-llm-gateway-credential-client-tls`) and mounts it. It sets
    `GATEWAY_CREDENTIAL_SERVICE_ADDR` (default `https://elitea-main:9446`) and
    `GATEWAY_CREDENTIAL_TLS_{CERT,KEY,CA}_FILE`.
  - The standalone compose stack mints `llm-gateway-client.crt` and `.key`
    with the runtime material and mounts them.
- Each replica caches a resolved secret for `GATEWAY_CREDENTIAL_CACHE_TTL`
  (`llmGateway.env.GATEWAY_CREDENTIAL_CACHE_TTL`, default `30s`, `0` turns it
  off, at most `300s`). **A changed or deleted provider secret takes up to
  this time to apply.** A provider answer of 401 or 403 drops the cached
  secret at once.
- When elitea-main does not answer, a model call fails with
  `credential_resolver_unavailable` (502). When elitea-main refuses the call's
  grant or a row, it fails with `credential_not_permitted` (403). A row whose
  secret does not resolve fails with `credential_secret_unresolved` (400).
- `ELITEA_GATEWAY_LITERAL_CREDENTIALS` (#2964) works as before. The gateway
  makes the decision from the stored row before it asks elitea-main: with
  `reject`, a provider credential in plain text fails with
  `literal_provider_credential` (400) and is never sent to elitea-main; with
  `accept`, elitea-main returns the value as it is.
- The gateway refuses to start without `GATEWAY_CREDENTIAL_TLS_*`, and with
  a malformed `GATEWAY_CREDENTIAL_CACHE_TTL`. It reads the client certificate
  again for each connection, so a renewed certificate applies without a
  restart.
- elitea-main's development opt-out `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS=true`
  serves no credential service, so with it every model call that needs a
  provider secret fails with 502.
- #3502: with `main.runtime.enabled=false`, the runtime material Secret
  (`main.runtime.material.secretName`) is now **required** while
  `llmGateway.credentialClientIdentity` is set. Before, elitea-main started
  without it and kept the platform listener closed.
- No migration.

**Who is affected.** Every install that runs the LLM gateway.

**What to do.**

1. Do not skip the release with #2973
   (`2026-12-10-2973-provider-credential-service.md`). The gateway needs an
   elitea-main that serves `ProviderCredentialService`.
2. **Roll out elitea-main before the gateway.** During a rolling upgrade, a
   gateway that reaches an older elitea-main pod gets `Unimplemented`, which
   fails the model call with 502. It never falls back to the vault. The chart
   rolls both Deployments in one release: if your pipeline rolls them at the
   same time, expect 502s until every elitea-main pod is new, or roll
   elitea-main first.
3. Runtime off (`main.runtime.enabled=false`): create the runtime material
   Secret with `runtime-ca.crt`, `content-server.crt` and
   `content-server.key` before you upgrade (`deploy/scripts/gen-runtime-certs.sh`
   mints them). Without the Secret, the elitea-main pod does not start. The
   chart now refuses `llmGateway.credentialClientIdentity: ""`: the gateway
   has no other secret source and does not start without its client
   certificate.
4. cert-manager must serve the runtime CA issuer (the default). With your own
   issuer, set `llmGateway.credentialClient.issuerRef`.
5. Remove `SECRETS_MASTER_KEY` from the gateway's environment when you
   prefer. The chart still renders it until #2975; the gateway ignores it.
6. On elitea-main, `ELITEA_VAULT_KEYRING_GATEWAY_DETACHED=true` is now safe
   once every gateway replica runs this release.
7. Standalone compose: run `deploy/scripts/standalone-stack.sh` (or
   `deploy/scripts/gen-runtime-certs.sh`) once. It adds the gateway client
   certificate to an existing runtime material tree.
