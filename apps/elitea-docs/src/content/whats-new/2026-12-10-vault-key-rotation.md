---
date: 2026-12-10
---
## Rotate the vault master key without downtime

**Online rotation of the vault master key.** Add a new key to the vault key ring, make it active, and `elitea-main vault rotate` moves every project key and every credential sealed under the master key (MCP and provider OAuth tokens, Microsoft app secrets, Entra delegations and sign-ins) onto it while the platform keeps serving. elitea-main also runs it by itself every ten minutes as the `main.vault_rotation` routine. A pass can be stopped and run again at any time, and each batch is recorded in the security audit trail. See the [Vault key rotation runbook](/deployment/vault-key-rotation-runbook).

**New project keys after an exposure.** `elitea-main vault rotate --rekey-projects` gives each project a new project key as well, so a project key that leaked before the rotation opens nothing afterwards.

**See what is left on an old key.** `elitea-main vault status` shows, per store, how many rows each key id still holds and when an old key id can be removed from the ring. elitea-main refuses to start if you remove a key id that rows still need.
