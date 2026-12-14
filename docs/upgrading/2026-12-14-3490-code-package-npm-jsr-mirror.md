# Code packages: npm and JSR registry mirror mode (#3490)

**What changed.**

- **New mode `mirror` in the `code_packages` Configuration section** (Code
  Packages), with new fields `npm_registry` and `jsr_registry` (and
  `crates_registry`, #3491). In `mirror` mode, JavaScript and TypeScript Code
  node preparation resolves npm packages only from `npm_registry` and JSR
  packages only from `jsr_registry`. Each URL is `https://<host>/<path>/`: a
  lower-case DNS host on port 443, no user name or password, ending with `/`.
  The preparation network grant names only the mirror hosts. An ecosystem
  without a mirror admits no package; a node that declares one does not run
  (`runtime.code_package_not_allowed`). A non-empty **Allowed Packages** list
  narrows the mirror further, exactly as in `allowlist` mode; an empty list
  does not.
- **Governed runs accept `mirror`.** A run under the governed credential
  profile carries `mirror` when that is the saved mode (and a registry is
  set), otherwise `allowlist` as before.
- **Prepared bundles record their mirror.** A bundle prepared in `mirror`
  mode carries `elitea-javascript-registries.json`, and execution resolves the
  prepared cache against those mirrors, still with no network access.
  Bundles prepared from the public registries are unchanged. Changing the
  mirror URL prepares affected nodes again on their next run.
- **Python** has no mirror yet (#3666): in `mirror` mode a Python Code node
  whose source contains `import` does not run.
- **Kubernetes preparation egress.** New chart values
  `sandboxKubernetes.preparation.registryMode` (`public`, the default, or
  `mirror`) and `sandboxKubernetes.preparation.mirrorCidrs`. With `mirror`,
  the preparation NetworkPolicy admits TCP 443 to the mirror CIDRs only;
  `resolverCidrs` must then be empty, and `mirrorCidrs` is refused in
  `public` mode.

**What you do.**

- Nothing, unless you want to use a mirror: the default stays `open`.
- To use a mirror: roll out the worker before Main (an earlier worker refuses
  a command with the new fields), set the chart's `registryMode: mirror` and
  `mirrorCidrs` to your mirror's addresses, then save **Code Packages** with
  mode `mirror` and the registry URLs. The chart value and the saved section
  are separate: a mirror whose addresses the NetworkPolicy does not admit
  fails preparation (closed).
- Authenticated mirrors (a token in the URL or a header) are not supported;
  the mirror must serve preparation without credentials, from inside the
  preparation namespace.
