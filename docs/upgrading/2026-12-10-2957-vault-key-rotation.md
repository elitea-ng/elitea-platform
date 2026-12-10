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
- `deploy/scripts/rewrap-centry-vault.py` reads keys from files only:
  `--to-key-file`, and `--from-key-file` to replace the `legacy` key. The
  flags `--from-key` and `--to-key` are gone, including where the #2958 note
  (`2026-11-24-2958-signing-secret-strength.md`, steps 3 and 4) uses them:
  write each key to a file (mode 0600) and pass `--from-key-file` and
  `--to-key-file` instead. It touches only rows on `legacy`. Once the LLM
  gateway no longer reads the vault (#2974), rotate with
  `elitea-main vault rotate` instead: it also moves the sealed credentials.
- New metric `elitea.vault.key_rotation.rows{store,outcome}`.

**Who is affected.** Nobody has to act on upgrade. Scripts that call
`rewrap-centry-vault.py --to-key <key>` or `--from-key <key>` must switch to
`--to-key-file <file>` and `--from-key-file <file>`.

**What to do.** Nothing to upgrade. To rotate the master key, follow the
"Vault key rotation runbook" in the deployment docs: add the new key id, make
it active, run `elitea-main vault rotate` until it changes nothing, check with
`elitea-main vault status`, wait 24 hours, then remove the old key id.

**Rolling upgrade and rollback.** While the active key id is `legacy`
(every deployment until #2974), the new release writes sealed values in the
same form as the previous one, so old and new replicas read each other's rows
and a rollback is safe. Values sealed under any other key id carry the key id
and do not open in an earlier release. To roll back after a rotation, first
make `legacy` active again, run `elitea-main vault rotate` until it changes
nothing (it writes the earlier form back), and only then roll back.
