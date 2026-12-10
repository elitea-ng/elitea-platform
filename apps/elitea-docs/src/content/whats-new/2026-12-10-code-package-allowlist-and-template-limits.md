---
date: 2026-12-10
---
## Code package allowlist and template size limits

**Choose which packages Code nodes may use.** The new **Code Packages** section of Configuration, next to Worker Egress, has two modes. **Open** (the default) admits any package, as before. **Allowlist** admits only the packages you list, such as `npm:lodash`, `jsr:@std/path` or `crates:serde@=1.0.200`. A Code node that declares another package does not run, and the pipeline says why. For JavaScript and TypeScript, the packages they depend on must be listed too. Runs under the governed credential profile always use the allowlist. Python Code nodes that import modules do not run under the allowlist yet. See [Configuration: Code package allowlist](/deployment/configuration#code-package-allowlist).

**Templates have a size limit.** A State modifier template, a Router condition or agent instructions can create at most about 16 MB in one render. A template that would build more fails with "the template exceeds its size or work limit" instead of using up the worker's memory. See [Control-flow nodes: State modifier](/how-tos/pipelines/nodes/control-flow-nodes#state-modifier).
