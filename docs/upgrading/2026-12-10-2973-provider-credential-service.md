# Provider credential service on elitea-main's platform listener (#2973)

**What changes.**

- elitea-main serves a new internal gRPC service,
  `elitea.gateway.v1.ProviderCredentialService`, on its platform listener
  (port 9446). Only the LLM gateway may call it. It returns the provider
  credentials and guardrail secrets of one gateway call, and only for a call
  that elitea-main itself made. The gateway does not use it yet: it moves to
  it in #2974, which is the step that lets it run without the vault master
  key.
- Every call that elitea-main makes to the gateway now carries the
  `x-elitea-credential-grant` metadata. An older gateway ignores it.
- The chart gains `llmGateway.credentialClientIdentity`, default
  `dns:elitea-llm-gateway`. It renders
  `ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS` on elitea-main.
- While that value is set, the platform listener opens whenever
  `llmGateway.enabled` is true, also with `main.runtime.enabled=false`. With
  the runtime off, elitea-main then reads `runtime-ca.crt`,
  `content-server.crt` and `content-server.key` from the runtime material
  Secret (`main.runtime.material.secretName`, default
  `elitea-runtime-material`), and the Deployment and Service expose port
  9446.
- The elitea-main NetworkPolicy admits the gateway pods to port 9446, and the
  gateway's egress NetworkPolicy admits elitea-main's port 9446.
- `deploy/docker-compose.standalone-full.yml` admits `dns:elitea-llm-gateway`.
- No migration and no route change.

**Who is affected.** A default install (runtime on) needs no action: the
listener and the material are already there. With
`main.runtime.enabled=false` the Secret is mounted as optional: an install
without it starts as before, elitea-main keeps the listener closed and logs
`platform listener not opened: its TLS files are absent`. A Secret that
carries only some of the three files stops the pod in the init container.

**What to do.**

- Runtime on: nothing.
- Runtime off: create the runtime material Secret with the three files above
  (`deploy/scripts/gen-runtime-certs.sh` mints them) before you upgrade to
  #2974, which needs the listener. Or set
  `llmGateway.credentialClientIdentity: ""` to keep the listener closed on
  purpose.
- Do not set `ELITEA_PROVIDER_CREDENTIAL_SERVICE_CLIENTS` in `main.env`: the
  chart refuses it.

**Monitoring.** elitea-main exports
`elitea_provider_credential_resolutions_total`, labelled by `outcome` only.
