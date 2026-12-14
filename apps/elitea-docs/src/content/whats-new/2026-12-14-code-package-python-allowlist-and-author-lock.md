---
date: 2026-12-14
---
## Python Code nodes under the package allowlist, and a package lock for Code nodes

**Python packages work under the allowlist.** A Python Code node that loads packages now runs under the Code package allowlist, and so on governed runs: preparation checks each requirement it finds against the list before anything is downloaded, then checks the packages they depend on. Before, such a node was refused whenever the allowlist applied. See [Code package allowlist](/deployment/configuration#code-package-allowlist).

**Pin what a Code node resolves.** The new **Package lock** field in a Code node's advanced settings (`package_lock` in YAML) pins the integrity of resolved packages, one `<package>@<version> <integrity>` pair per line. Preparation fails when a pinned package resolves with other content, in JavaScript, TypeScript, Python and Rust.
