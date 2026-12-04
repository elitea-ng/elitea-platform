# Security signal keys: the elitea-main image ships the key bootstrap tool (#2638, ADR-0058)

**What changes.**

- The elitea-main image has a new binary, `/elitea-key-bootstrap`. It
  creates the Kubernetes Secrets that hold the security signal keys, once:
  for each key group it reads the group's Secret and, when the Secret does
  not exist, generates every key of the group and creates the Secret in one
  request. It never updates, completes or replaces a Secret that exists,
  and a second run changes nothing.
- The groups are the Elitea Secret (deployment HMAC key, signing key and
  the gateway's signing public keys), the LLM gateway Secret (content
  digest key and signing private key) and one Secret per named operator
  sink (its pseudonym key). The Secret names come from
  `ELITEA_KEY_BOOTSTRAP_MAIN_SECRET`, `ELITEA_KEY_BOOTSTRAP_GATEWAY_SECRET`,
  `ELITEA_KEY_BOOTSTRAP_SINK_NAMES` and
  `ELITEA_KEY_BOOTSTRAP_SINK_SECRET_PREFIX` (or the matching flags).
- The Secrets it creates are owned by neither Helm nor Argo CD (they carry
  no `app.kubernetes.io/instance` label), so a sync, a rollback or an
  uninstall leaves the keys in place.

**Who is affected.** Nobody yet: nothing runs the tool in this release. The
chart's pre-install and pre-upgrade hook Job that runs it, with its service
account and the mounts of the Secrets, comes with ADR-0058 E0.14c (#2639).
Until then every security signal key still reports `missing`, as described
in the note `2026-12-03-2560-security-signal-keys-main.md`.

**What to do.** Nothing on a Helm install. A deployment that does not use
the chart can run the tool once from a pod whose service account may `get`
and `create` Secrets in its namespace, with `-dry-run` first to see what it
would create (it prints Secret and key names only, never key material).
Back the created Secrets up with your other Secrets: losing the deployment
HMAC key or a pseudonym key loses the joins between signals, not the
signals.
