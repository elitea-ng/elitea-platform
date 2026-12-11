# LLM gateway credentials: grant bound to the call's model, cache dropped by change event (#3501, #3515)

**What changed.**

- Each gateway call carries a scope token beside the credential grant (metadata `x-elitea-credential-scope`). The token names the model of the call. elitea-main resolves only the provider credentials that this model can use. A call that dispatches no model resolves no secret. Image edits and transcriptions keep the project scope. The grant itself does not change.
- elitea-main publishes `elitea.credentials.v1.changed` on NATS after a provider credential row, a project vault, a model row or a routing rule changes, and after a project delete. Every gateway replica then drops the matching cached secrets. `GATEWAY_CREDENTIAL_CACHE_TTL` is now the backstop only.

**Who is affected.** Every install with the LLM gateway. Installs that run their own NATS (`nats.enabled=false`) must change their NATS configuration.

**What to do.**

1. Upgrade elitea-main and the LLM gateway in any order. A rolling upgrade is safe while old and new pods run together. A call without a scope token keeps the project scope of the release before: an old gateway does not forward the token, an old elitea-main does not mint it, and an old elitea-main replica ignores it. The model scope applies to a call only when the elitea-main replica that mints it, the gateway and the elitea-main replica that resolves it are all new.
2. With the bundled NATS (`nats.enabled=true`), do nothing more. The chart adds the new flow.
3. With your own NATS, add the flow that the chart renders (`deploy/helm/elitea/NATS.md`, `deploy/helm/elitea/values.yaml`):
   - account `MAIN`: `exports: [{stream: "elitea.credentials.v1.changed", accounts: [GATEWAY]}]`;
   - account `GATEWAY`: `imports: [{stream: {account: MAIN, subject: "elitea.credentials.v1.changed"}}]`;
   - user `elitea-main`: add `elitea.credentials.v1.changed` to its publish allow list;
   - user `elitea-llm-gateway`: add `elitea.credentials.v1.changed` to its subscribe allow list.
   Without this flow, elitea-main logs a refused publish, counts it as `refused`, and the gateway gets no events. Secrets then take up to `GATEWAY_CREDENTIAL_CACHE_TTL` to change, as before.
4. Make sure that elitea-main has `ELITEA_EVENTS_NATS_URL` and that the gateway has `GATEWAY_NATS_URL`. Without them, only the TTL applies.
5. Optional: watch `elitea_credential_change_publishes_total{outcome="failed"}` on elitea-main and `gateway_credential_change_events_total{outcome="malformed"}` on the gateway.
