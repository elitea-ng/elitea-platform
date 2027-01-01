---
date: 2026-12-31
---
## Choose where the project keys of file encryption are kept

**More roots for the project keys.** The key that wraps each project's file key can now live in OpenBao or Vault Transit, AWS KMS, Google Cloud KMS or Azure Key Vault, besides the vault key ring. Each provider works with the identity of the pod, so no long-lived key goes into the chart. Nothing changes unless you configure one. See [Root of the project keys](/deployment/object-encryption-roots).

**Move between roots.** `elitea-main storage-encryption rewrap --to <provider>` rewraps the project keys only, never a file. It can be stopped and run again, it opens every key under the new root before it replaces the old wrapping, and it never leaves a key without a working wrapping.

**Private endpoints and safe moves.** A root on a private address (PrivateLink, Azure private link, Private Service Connect, an OpenBao in the cluster) is reached by naming its range in `ELITEA_OBJECT_ENCRYPTION_EGRESS_ALLOWLIST`. Before a move starts, `rewrap` prints the key the target wraps under and waits for `--confirm <key id>`. A key that does not open is counted and the pass goes on. A root that cannot be reached at start no longer stops the service.
