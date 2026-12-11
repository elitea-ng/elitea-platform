# The LLM gateway gets no vault master key from the chart or the compose stacks (#2975)

**What changes.**

- Since #2974 the LLM gateway ignores `SECRETS_MASTER_KEY`: it takes every
  provider and guardrail secret from elitea-main's ProviderCredentialService.
  The deployment files now match.
- The `elitea` chart no longer renders `SECRETS_MASTER_KEY` into the gateway
  Deployment, and refuses `SECRETS_MASTER_KEY` and
  `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS` in `llmGateway.env` and
  `llmGateway.secrets`. The default `llmGateway.secrets.SECRETS_MASTER_KEY`
  entry is gone.
- elitea-main's key reference moves to a new value, `vault.masterKey`, with the
  same default as before: Secret `elitea-llm-gateway-secrets`, key
  `secrets-master-key`. An existing Secret keeps working untouched.
  `main.secrets.SECRETS_MASTER_KEY` and `vault.keyring` still override it.
- `docker-compose.standalone-full.yml` and the native standalone stack
  (`deploy/native/standalone-full.mjs`) no longer pass the key to the gateway.
  CI fails if a compose file, the native process table or a values file gives
  the gateway the key again.

**Who is affected.** A values file that sets `llmGateway.secrets.SECRETS_MASTER_KEY`
or `llmGateway.env.SECRETS_MASTER_KEY` (or the gateway's
`ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS`) now fails `helm template` / `helm upgrade`
with a message naming the entry. Argo CD applications and GitOps values that
override `llmGateway.secrets` wholesale are the usual place.

**What to do.**

1. Delete the `SECRETS_MASTER_KEY` and `ELITEA_DEV_ALLOW_UNWRAPPED_SECRETS`
   entries from `llmGateway` in your values. If elitea-main used that
   reference (the default) and you pointed it at a different Secret, move the
   same `secretName` and `key` to `vault.masterKey` (or
   `main.secrets.SECRETS_MASTER_KEY`).
2. Keep the Secret itself: elitea-main still reads it. The gateway pods no
   longer receive the key, so an existing gateway secret value is simply unused
   by the gateway.
3. External Secrets Operator installs need no change: the property
   `elitea-llm-gateway-secrets/secrets-master-key` is still synced for elitea-main.
4. Compose users who copied the standalone stack: remove `SECRETS_MASTER_KEY`
   from the gateway service; keep it on elitea-main.

Upgrade elitea-main before the gateway (see #2974).
