---
date: 2026-12-14
---
## Code packages from your own registry mirrors

**Point Code-node package preparation at your mirrors.** **Configuration › Code Packages** has a third mode, **Mirror**. Code nodes then resolve npm, JSR and Rust crates only from the mirror registries you enter (for example `https://npm.mirror.example/` or `sparse+https://crates.mirror.example/index/`), never from the public registries. An ecosystem with no mirror admits no package. A package list, if you keep one, still narrows what the mirror may serve. Runs under the governed credential profile accept Mirror as well as Allowlist. On Kubernetes, set `sandboxKubernetes.preparation.registryMode: mirror` with the mirror addresses so that preparation can reach only those. See [Configuration: Code package allowlist](/deployment/configuration#code-package-allowlist).

**Rust dependencies of dependencies are checked.** Under a package list, Rust preparation now refuses any crate in the resolved lock that the list does not name, as JavaScript preparation already did. List the crates your crates depend on too.
