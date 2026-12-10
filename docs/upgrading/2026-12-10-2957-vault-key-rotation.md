# Online vault master key rotation (#2957)

**What changes.**

- Every credential sealed under a key derived from the vault master key now
  records the key id it was sealed under, inside the sealed value: MCP OAuth
  clients and tokens, provider OAuth grants and consent states, Microsoft app
  client secrets, Microsoft sign-in states and handoffs, Entra delegations and
  sign-in assertions, governed MCP authorization references and MCP response
  cursors. A value written before this release names none and opens as
  `legacy`, so no row is rewritten on upgrade and nothing needs a migration.
- New command `elitea-main vault status` prints how many rows each store holds
  under each key id, and whether each key id can be removed from the ring.
- New command `elitea-main vault rotate [--rekey-projects]` moves every
  project key and every sealed credential onto the ring's active key id while
  the platform serves. `--rekey-projects` also gives those projects a new
  project key. It is restartable and idempotent, and each batch writes a
  security audit event (`vault.key_rotation.*`).
- New routine `main.vault_rotation` runs the same pass (re-wrap only) every
  ten minutes on one replica. It changes nothing while every row is already on
  the active key id, which is every deployment that never changed it.
- The key ring no longer has to hold `legacy`. elitea-main now refuses to
  start when a stored project key **or a live sealed credential** names a key
  id the ring does not hold. The rule that the active key id stays `legacy`
  until `ELITEA_VAULT_KEYRING_GATEWAY_DETACHED=true` (#2974) is unchanged.
- `deploy/scripts/rewrap-centry-vault.py` now only wraps unwrapped project
  keys, and reads the key from `--to-key-file`. `--from-key` and `--to-key`
  are gone: rotate with `elitea-main vault rotate` instead.
- New metric `elitea.vault.key_rotation.rows{store,outcome}`.

**Who is affected.** Nobody has to act on upgrade. Scripts that call
`rewrap-centry-vault.py --to-key <key>` must switch to `--to-key-file <file>`.

**What to do.** Nothing to upgrade. To rotate the master key, follow the
"Vault key rotation runbook" in the deployment docs: add the new key id, make
it active, run `elitea-main vault rotate` until it changes nothing, check with
`elitea-main vault status`, wait 24 hours, then remove the old key id.

**Rollback.** Values sealed under a key id other than `legacy` do not open in
an earlier release, which reads every sealed value as `legacy`. Roll back only
while the active key id is still `legacy`, or move every row back first: make
`legacy` active again and run `elitea-main vault rotate`.
