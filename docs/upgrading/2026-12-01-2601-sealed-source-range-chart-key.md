# Sealed break-glass sign-in: the chart key of the source range (#2601, ADR-0059 R2.7c)

**What changed.**

- New optional chart key `main.breakGlass.sealedSourceCidrs` (a list of
  CIDRs, empty by default). The chart sets it on the Main workload only, as
  `ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS` (comma-separated), and on no other
  workload or ConfigMap. Empty renders no variable, so the sealed sign-in page
  admits every address, as before.
- **New render guard.** A non-empty range while `global.trustedProxyCidrs`
  (or an explicit `main.env.ELITEA_TRUSTED_PROXY_CIDRS`) is empty fails
  `helm template` / `helm upgrade`. Behind an ingress Main sees the client
  address only through the trusted proxy list; without it the range admits or
  refuses everyone.
- The values schema refuses a range entry that is not a CIDR.

**No migration.**

**Who is affected.** Operators who set `ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS`
through the Main workload's extra environment after #2600: move the value to
`main.breakGlass.sealedSourceCidrs` and remove the extra variable, so the
render guard checks it. Set `global.trustedProxyCidrs` first. Record an
address inside the range that does not depend on the identity provider (see
the [break-glass runbook](../../apps/elitea-docs/src/content/docs/deployment/break-glass-runbook.mdx#the-address-inside-the-source-range)).

**Rollback.** The previous chart ignores the key: the variable is not set and
the page admits every address.
