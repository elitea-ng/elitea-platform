# Changelog

Each release of the `elitea` command line has one entry. The newest entry must be
for the version in `package.json` (`scripts/ci/check-pi-elitea-release.mjs`, run
for this package, fails the pull request otherwise).

## 0.1.0-beta.1 - 2026-12-22

- First beta, published as `@elitea-ng/cli` under the npm tag `beta`. `elitea login` (browser with PKCE and a loopback redirect, or `--no-browser` to paste the address the browser ends on), `elitea logout` (revokes on the server, then removes the session here), `elitea whoami`, `elitea token` (a fresh access token and nothing else on standard output, for tools that take a key from a helper command), `elitea ask <agent> <question>` and `elitea resume`.
- Sign-in, the token store with its cross-process lock, the API client and the event stream come from the shared client core that the Pi extension also uses, so two terminals that refresh at the same time do not end each other's session.
