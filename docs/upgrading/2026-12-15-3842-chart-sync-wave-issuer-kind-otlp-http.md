# Chart 7.11.0: Argo CD sync stalls on the OTel client certificate, namespaced Issuers, and plain-http OTLP overrides (#3842)

**What changes.** Three traps of the 7.11.0 upgrade are closed.

- **Sync-wave deadlock.** The OTel collector's server Certificate and every
  component's client Certificate (`otelCollector.mtls`) are now in Argo CD
  sync-wave `-5`, the wave of elitea-vector, which mounts its client
  certificate. In 7.11.0 they had no wave (0): Argo CD waited for elitea-vector
  to be healthy before wave 0, and the pod waited on a Secret that wave 0 would
  have created. A plain `helm upgrade` was never affected.
- **Issuer kind.** The render now refuses `certManager.issuers.create: false`
  with a per-component `issuerRef` of kind `Issuer` (naming that CA, or an issuer
  of your own) while the chart-wide kind is still the default `ClusterIssuer`, when a certificate that names no
  issuer of its own (the OTel collector's, the LLM gateway's credential client)
  would take that default. No certificate's issuer changes.
- **Plain-http OTLP override.** The render now refuses an `http://`
  `OTEL_EXPORTER_OTLP_ENDPOINT` (or `_TRACES_`, `_METRICS_`, `_LOGS_`) in the
  `env` of `main`, `scheduler`, `llmGateway`, `deepwiki`, `inventory` or
  `vector` that is enabled, and does not set `OTEL_SDK_DISABLED`, while `otelCollector.mtls` is on: the chart mounts the OTLP client
  certificate, and the process refuses to start with both.

**Who is affected, and what to do.**

- **Stuck on 7.11.0 mid-sync (Argo CD).** Either create the Certificate
  `elitea-otel-collector-client-vector` by hand from the rendered chart
  (`helm template ... | yq 'select(.kind == "Certificate" and .metadata.name == "elitea-otel-collector-client-vector")' | kubectl apply -f -`),
  or terminate the sync, upgrade to the first chart release after 7.11.0 (the one whose changelog lists #3842) and sync again. Run the `helm template` command against that fixed chart with your own values, not against the 7.11.0 chart you already have: only the fixed chart renders the wave annotation. Argo CD then
  finishes; the other certificates follow.
- **Namespaced Issuers (`certManager.issuers.create: false`).** Set
  `certManager.issuers.internal.kind: Issuer` and
  `certManager.issuers.runtime.kind: Issuer` when your issuers are namespaced.
  Without it the render now fails, naming the setting; before, it rendered
  certificates that named a ClusterIssuer that does not exist, so they were
  never issued and the pods that mount them never started. If you keep
  ClusterIssuers, change nothing.
- **A plain-http OTLP endpoint in a component `env`** (for example
  `http://elitea-otel-collector:4318` in `main.env` or `scheduler.env`): remove
  it. The chart default is the collector's mTLS endpoint. To keep plaintext
  telemetry, set `otelCollector.mtls.enabled: false` instead.

Docs: the sync-wave table and "The wave rule and the issuer kind" in
`apps/elitea-docs/src/content/docs/deployment/argocd.mdx`.
