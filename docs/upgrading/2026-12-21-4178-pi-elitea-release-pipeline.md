# The Pi extension is published to npmjs and GitHub Packages on each stable release

Issue: #4178.

What changed: the Pi extension (`pi-elitea-ng`, in `extensions/pi-elitea`) is now published by the release workflow. On each stable release it is checked (version, lockfile and changelog agree; typecheck, tests, pack), then published to npmjs as `pi-elitea-ng` (trusted publishing, with a provenance attestation) and to GitHub Packages as `@elitea-ng/pi-elitea-ng`. A version already on a registry is skipped. The extension's version is its own (`package.json`), bumped in the pull request that changes it, with a matching entry in `extensions/pi-elitea/CHANGELOG.md`. A pull request that touches the extension now runs its checks, and must raise the version (with a matching dated changelog entry).

Who is affected: developers who install the extension. Nothing changes for a deployment, its configuration or its API. To install from GitHub Packages, point the `@elitea-ng` scope at `https://npm.pkg.github.com` with a token that can read packages; the README of the extension has the commands. The test version `0.0.0-stage` that exists on npmjs is not for use; install the latest version.
