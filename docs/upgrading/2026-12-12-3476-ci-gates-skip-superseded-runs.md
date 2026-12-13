# CI gates: a superseded run ends cancelled, not red (#3476)

**Who is affected:** contributors and anyone who reads pull request checks or
writes a branch rule on them. No product, configuration or schema change.

When a newer push or `ready_for_review` starts a newer CI run for a pull
request, the `ci-<pr>` concurrency group cancels the older run. Its
`fast-gate` and `ci-gate` used to report the cancelled path filter as a red
failure. Each gate now runs `scripts/ci/ci-gate-superseded.mjs` first. When a
newer run of the same pull request exists, the gate cancels its own run, and
the check shows **cancelled** (grey). The newer run carries the verdict.

Nothing else changes. A cancelled filter with no newer run behind it still
fails the gate red, for example after a timeout or when the only run was
cancelled by hand. A fork's read-only token cannot cancel, so its gate stays
red too. A cancelled check never satisfies a required status check.

Both gate jobs now hold `actions: write` for that one call.
