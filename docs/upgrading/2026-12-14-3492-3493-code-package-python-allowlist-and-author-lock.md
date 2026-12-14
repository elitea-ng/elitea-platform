# Code packages: Python under the allowlist, and an author package lock (#3492, #3493)

**What changes.**

- Under the Code package allowlist (`code_packages` in `allowlist` mode,
  and every governed run), a Python Code node is no longer refused because
  its source contains `import`. The preparation request now carries the
  list, and the Python preparation step checks every requirement it
  discovers, auto-loaded imports included, before it downloads anything,
  then every resolved package by name. `micropip` and `packaging` (the
  preparation step's own tooling) need no entry.
- A Code node may declare `package_lock`: a mapping of a resolved package
  (`<name>@<version>`, or a JSR module URL) to its integrity. The worker
  puts it on the preparation request, so it is part of the preparation
  fingerprint, and each preparer (JavaScript/TypeScript, Python, Rust)
  fails when a pinned package resolves differently. Main's pipeline
  validation (`R_CODE_PACKAGE_LOCK`) and the worker refuse a lock outside
  its bounds (1 to 2048 entries), and a Rust lock without
  `dependencies`. A node with a lock fails where no preparation job would
  run (a worker without a preparation profile), instead of running
  unchecked.

**Who is affected.**

- Allowlist and governed deployments with Python Code nodes: nodes that
  were refused now prepare, and are refused only when a requirement or a
  resolved dependency is outside the list. Add the Python packages your
  pipelines use, and the packages they depend on, as `pypi:<name>`
  entries before you rely on them. An entry with a version admits only a
  `micropip.install` requirement with exactly that text, never a plain
  `import`. A Python refusal surfaces as the Code
  node's preparation failure, not as the allowlist message.
- Python preparation requests under an allowlist have a new fingerprint,
  so a Python node prepared under `open` prepares again once under the
  allowlist. Nodes without a lock keep their fingerprint.

**What to do.** Roll out the worker and the code-runner images together:
an older preparer refuses a request that carries `packages` or
`author_lock`, which fails preparation closed. No configuration change is
required.
