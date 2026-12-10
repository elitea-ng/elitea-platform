# Code package allowlist, narrowed JavaScript preparation and pinned images (#2969)

**What changed.**

- **New Configuration section `code_packages` (Code Packages).** It sits next
  to Worker Egress and is read with `agents.governance.view` and saved with
  `agents.governance.manage`. `open` (the default) keeps the behaviour of
  earlier releases. `allowlist` admits only the listed packages: a Code node
  that declares another one does not run, and no preparation job starts for
  it. Entries are `<ecosystem>:<name>` or `<ecosystem>:<name>@<version>`
  (`npm`, `jsr`, `pypi`, `crates`). An entry with a version admits only that
  exact version text; no version range is evaluated. See
  [Configuration: Code package allowlist](/deployment/configuration#code-package-allowlist).
- **Governed runs always use the allowlist.** A run under the governed
  credential profile carries `allowlist` mode whatever the section says. With
  no saved entries, a governed Code node that declares a package does not run.
- **Transitive JavaScript packages are checked.** JavaScript and TypeScript
  preparation also refuses a package of the resolved lock that the list does
  not name (by name), so list the dependencies of your packages too. For Rust,
  only the crates in `[dependencies]` are checked in this release.
- **Python under the allowlist is refused.** A Python Code node whose source
  contains `import` does not run while the allowlist applies (fail closed); a
  node without one still runs. Governed deployments with such Python Code nodes
  stop at those nodes after the upgrade.
- **JavaScript preparation has no environment access.** The JavaScript and
  TypeScript preparation job runs with `--deny-env` instead of `--allow-env`.
- **New runtime error.** `runtime.code_package_not_allowed` (wire code
  `PIPELINE_CODE_FAILED`, not retryable) with the sentence "The Code node did
  not run because it declares a package that the platform's Code package
  allowlist does not name." The worker logs `pipeline.code_package_not_allowed`
  with the refused package.
- **Images.** The code-runner image build resolves its Deno cache only against
  the committed lock (`--frozen`). The workspace-runner runtime base is pinned
  by digest. The pins are checked in `image-matrix.yml`
  (`scripts/ci/check-image-pins.mjs`). The digest is moved by hand, like the
  other base images: Dependabot has no `docker` entry.

**What you do.**

- Nothing, for a deployment that does not use the governed credential profile:
  the section is `open` until an administrator saves it, and commands are
  unchanged until then.
- Under the governed profile: before you upgrade, list the packages your Code
  nodes declare, and for JavaScript their dependencies, and save them in
  **Configuration › Code Packages**. Move Python Code nodes that import modules
  to a non-governed deployment, or remove their imports.
- Roll out the worker before Main. A worker of an earlier release refuses an
  agent command that carries the allowlist (an unknown field). Main adds it to
  every agent command once the section is saved, and to every governed run
  from the start: under the governed profile, an older worker refuses governed
  agent runs until it is upgraded. Do not save the section until every worker
  runs this release.

**Not in this release.** A private registry mirror mode, the Python allowlist,
transitive crates, and an author lock supplied through the node declaration
are follow-ups.
