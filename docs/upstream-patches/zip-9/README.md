# Upstream submissions: zip 9

## Why this directory exists

The release image scan failed on `zip` 8.6.0 and `zip` 2.x advisories:

| Advisory | Severity | Fixed in |
| --- | --- | --- |
| CVE-2026-115905 | CRITICAL | `zip` 9.0.5 |
| CVE-2026-115907 | HIGH | `zip` 9.0.0 |
| CVE-2026-115908 | HIGH | `zip` 9.0.0 |
| CVE-2026-115909 | HIGH | `zip` 9.0.0 |

Every direct `zip` dependency in this repository is `=9.10.1` (it was `=9.1.3` when the table below was written). Each
flagged copy arrives through a third-party crate. Four upstream crates hold the
old major versions.

This repository corrects the build with vendored copies and
`[patch.crates-io]`. A vendored copy makes us the maintainer of that code.
Each submission here ends one vendored copy. Send the submissions, then delete
the matching vendored crate when upstream publishes the fix.

## The submissions

| Directory | Upstream repository | Change |
| --- | --- | --- |
| `xberg/` | `xberg-io/xberg` | Admit `calamine` 0.37, which uses `zip` 9 |
| `calamine/` | `tafia/calamine` | Correct 36 doc tests that fail from the published archive |

The three zavora submissions that stood in this table (`zavora-xlsx`,
`zavora-docx`, `zavora-slide`) were merged and released as 0.2.0 on 2026-12-07,
so their directories are gone (see Status). What is still ours to send for the
zavora slide crates is in `docs/upstream-patches/zavora-slide/`.

`calamine` needs no `zip` submission. Upstream corrected that in 0.37.0. Its
submission here reports a separate defect, which every release holds.
`candle-core` needs no submission. Upstream corrected it in 0.11.1.

## How to submit

1. Read the directory's `ISSUE.md` or `PR.md`.
2. Open the issue or the pull request on the upstream repository.
3. Attach the `.patch` file if the directory holds one.
4. Record the upstream issue or pull-request URL in this file.

## Status

| Upstream | Submitted | URL |
| --- | --- | --- |
| `xberg-io/xberg` | No | — |
| `tafia/calamine` (doc-test issue) | No | — |
| `tafia/calamine` (skip an entry whose name does not decode) | Yes, PR | https://github.com/tafia/calamine/pull/772 |
| `zavora-ai/zavora-xlsx` (zip 9, name handling, test directories) | Yes, PR, merged 2026-12-07 and released in 0.2.0; the copy here is deleted | https://github.com/zavora-ai/zavora-xlsx/pull/2 |
| `zavora-ai/zavora-docx` | Yes, PR, merged 2026-12-06 and released in 0.2.0; the copy here is deleted | https://github.com/zavora-ai/zavora-docx/pull/3 |
| `zavora-ai/zavora-slide` | Yes, PR, merged 2026-11-03 and released in 0.2.0; the copies here are deleted | https://github.com/zavora-ai/zavora-slide/pull/3 |

The calamine PR is not a `zip` version change: master is already on `zip` 9.
It restores the zip 8 behaviour, in which one entry whose name does not decode
never aborted the open of a workbook. libs/rust/vendor/README.md records the
same patch in the vendored copy.

## Note on xberg

The `xberg` submission holds no patch file. The fix is a dependency range, not
code. This container cannot clone and build third-party sources, so nobody
verified the `calamine` 0.36 -> 0.37 call sites here. The upstream maintainer
owns that step.

## Note on the two defect reports

Two submissions reported a defect that is not a `zip` version. Both came out of
the verification of this upgrade.

`tafia/calamine` excludes `tests/**/*` from the published archive, and 36 doc
tests open a fixture from that directory. The doc tests cannot pass from the
archive. This repository does not correct them locally. A local correction needs
the fixtures, which are binary files that `no-binaries.yml` refuses, or 36 edits
to vendored source. Each edit makes the `diff -r` review of the vendored copy
harder. The vendored copy keeps the upstream text.

`zavora-ai/zavora-xlsx` had four test suites that wrote to a relative `output/`
directory, and no test created it. The vendored copy corrected that. Upstream
took the same correction (pull request 2) and 0.2.0 carries it, so the copy and
its submission note are gone.
