# Code packages: transitive crates under the allowlist, crates mirror (#3491)

**What changed.**

- **Every resolved crate is checked.** Under a Code package list
  (`allowlist` mode, or `mirror` mode with entries), Rust Code node
  preparation checks every crate of the generated `Cargo.lock` that the
  declared crates bring in, directly or transitively, by name, before any crate is
  downloaded or any prepared bundle is published. A crate the list does not
  name fails preparation. Names compare case-folded with `-` and `_` equal; a
  version on an entry applies to the declaration only. The crates the
  platform's own Rust wrapper needs (`serde_json` and its dependencies) are
  not checked unless a declared crate needs them too.
- **Crates mirror.** In `mirror` mode, the new `crates_registry` field
  (`sparse+https://<host>/<path>/`) replaces crates.io for preparation
  through Cargo source replacement, written to the preparation's scratch
  Cargo home only; `cargo vendor` runs with `--respect-source-config` so the
  crates download from the mirror too. The prepared lock keeps the crates.io source and the
  vendored layout, and execution stays `--locked --offline`. Without a crates
  mirror, `mirror` mode admits no crate.
- The preparation NetworkPolicy's `mirror` mode
  (`sandboxKubernetes.preparation.registryMode`, `mirrorCidrs`) is shared with
  the npm and JSR mirror (#3490).

**What you do.**

- If you use `allowlist` with Rust Code nodes, add the crates your declared
  crates depend on to **Allowed Packages** before you upgrade (`cargo tree`
  lists them), or those nodes stop preparing. Nodes prepared before keep their
  bundle only until they are prepared again.
- To use a crates mirror, follow the steps in the #3490 note, with
  `crates_registry` set.
