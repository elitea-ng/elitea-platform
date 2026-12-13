# CI gates skip a superseded run instead of failing it (#3476)

**Who is affected:** contributors and anyone who reads pull request checks or
writes a branch rule on them. No product, configuration or schema change.

`fast-gate` and `ci-gate` in `.github/workflows/ci.yml` now run with
`if: ${{ !cancelled() }}` instead of `if: always()`. When a newer push or
`ready_for_review` supersedes a CI run, the whole run is cancelled; the gates of
that run are now **skipped** (grey) instead of reporting the cancelled `changes`
job as a red failure. They still run, and fail, when a job they need failed or
was cancelled on its own (a timeout). The newer run carries the verdict.

`scripts/ci/check-tiering.mjs` refuses a gate that uses `always()` or lacks
`!cancelled()`.
