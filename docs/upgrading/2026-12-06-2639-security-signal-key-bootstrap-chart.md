# Chart: security signal key bootstrap Job, key mounts and existingSecret (#2639, ADR-0058)

**What changes.**

- A new hook Job, `<release>-security-signal-key-bootstrap`, runs
  `/elitea-key-bootstrap` (in the elitea-main image) on every install and
  upgrade. It is a Helm `pre-install,pre-upgrade` hook and an Argo CD
  `PreSync` hook (weight and wave `-5`). Its ServiceAccount, Role and
  RoleBinding are hooks at `-10`. The Role grants `get` on the Job's own
  Secrets by name and `create` on `secrets`. Kubernetes cannot limit `create`
  by name, so this account can create any Secret in the namespace. Only this
  one tool uses it, and the tool never updates, patches or deletes a Secret.
- The Job creates each security signal key Secret that does not exist yet:
  `elitea-security-signal-keys` (elitea-main), `elitea-security-signal-gateway-keys`
  (the LLM gateway) and `elitea-security-signal-sink-<sink>` for each name in
  `main.securitySignals.keys.sinkNames`. It never changes a Secret that
  exists. The chart renders no key material, so every render is identical.
- elitea-main and the gateway now mount these Secrets with `optional: true`
  (under `/etc/elitea/security-signal-keys/`). The key file variables
  (`ELITEA_SECURITY_SIGNALS_*_KEY_FILE`, `..._SINK_KEYS_DIR`) now point into
  the mounts by default instead of being empty.
- New Helm keys under `main.securitySignals.keys`: `main.existingSecret`,
  `main.mountPath`, `gateway.existingSecret`, `gateway.mountPath`,
  `sinks.secretPrefix`, `sinks.mountPath` and `bootstrap.onFailure`,
  `bootstrap.backoffLimit`, `bootstrap.activeDeadlineSeconds`
  (default 600, which covers scheduling and the image pull) and
  `bootstrap.resources`. The Job takes `main.nodeSelector`, `main.affinity`
  and `main.tolerations`. The existing path keys (`hmacKeyFile` and the rest)
  are now overrides: empty means the file in the mount. `sinkNames` now
  accepts DNS labels only (no `_`), the rule elitea-main's loader already
  applied.
- **`main.securitySignals.keys.bootstrap.onFailure`, default `continue`.**
  With `continue`, a failed Kubernetes API call is logged in the Job's pod and
  the install or upgrade goes on. The keys it did not create stay missing:
  posture names them, the key state metrics show them, and nothing is signed
  with them. With `abort`, such a failure fails the hook, and with it the
  install, the upgrade or the Argo CD sync. A configuration error (a bad sink
  name) fails the hook in both modes. The tool gained the matching setting
  `ELITEA_KEY_BOOTSTRAP_ON_API_FAILURE` (`-on-api-failure`, default `abort`
  when run by hand).

**Who is affected.** Every Helm and Argo CD install. On the first upgrade with
this chart the Job creates the keys. An install that already holds Secrets
under these names (made by hand with the tool) keeps them. An install that
mounted its own keys through an overlay and set the path keys keeps working,
because a path you set wins.

**What to do.**

- Nothing for a default install. Back up the new Secrets (they survive
  `helm uninstall` and an Argo CD prune on purpose): see "Backups" in
  `apps/elitea-docs/src/content/docs/deployment/operations.mdx`.
- **Strict installs set `main.securitySignals.keys.bootstrap.onFailure: abort`**,
  so a Job that cannot reach the Kubernetes API fails the upgrade instead of
  leaving the keys missing.
- Where a default-deny egress NetworkPolicy covers the namespace, allow egress
  to DNS and the API server's endpoints from pods labelled
  `app.kubernetes.io/name=elitea-security-signal-key-bootstrap`.
- To keep the keys in a secret manager, create the Secrets yourself, set
  `main.securitySignals.keys.main.existingSecret` and `.gateway.existingSecret`,
  and fill them through `externalSecrets`. With both set, the Job is not
  rendered. If only one is set, put the gateway's public key into Elitea's
  Secret (`gateway-public-keys.json`) yourself.
- If the Job fails, read it with
  `kubectl -n <namespace> logs job/<release>-security-signal-key-bootstrap`,
  fix the cause and upgrade (or sync) again.
