# Changelog

Each release of `pi-elitea-ng` has one entry. The newest entry must be for the
version in `package.json` (`scripts/ci/check-pi-elitea-release.mjs` fails the
pull request otherwise). `whats-new.json` is the short, user-facing list and is kept by hand.

## 0.2.0 - 2026-12-21

- New commands: `/elitea-logout` revokes the sign-in on the server, and `/elitea-devices` lists and revokes your signed-in devices.
- The footer shows the active Elitea project, or that you are signed out; the greeting appears once per version, and the first run shows the setup steps.
- Sign-in and `/elitea-status` check the minimum client version the deployment asks for before a browser opens.
- Switching projects is reliable: a permission or sign-in error is reported as such, not as "no usable project", and the state file is readable only by you.
- Manual sign-in needs the full redirect address, and the browser's success page is no longer cut off.
- A documentation page covers installation, administrator registration, commands and troubleshooting.

## 0.1.2 - 2026-12-21

- `elitea_ask` keeps the partial answer when it runs out of time or the connection breaks, and the new `elitea_ask_resume` tool continues reading that answer.
- Sign-in ends after 5 minutes with the exact registration an administrator must make, instead of waiting without end; a personal access token works while discovery is down.
- Token errors say what happened (expired sign-in, revoked device, client too old, rate limit), and a temporary failure keeps you signed in.
- Requests have a timeout, and reads are retried on temporary gateway errors; event streams with CRLF or CR line endings are read correctly.
- `$ENV` and `${ENV}` in the `models.json` `apiKey` are resolved the way Pi resolves them, and `elitea_discovery` asks the correct address.

## 0.1.1 - 2026-12-21

- The package is now published by CI on each stable release, to npmjs (with a provenance attestation) and to GitHub Packages as `@elitea-ng/pi-elitea-ng`; this changelog ships in it.

## 0.1.0 - 2026-12-20

- Sign in with the browser (RFC 8252): `/login elitea` opens the Elitea sign-in flow and mints a native access token, not just a personal access token.
- Elitea toolkits, agents, pipelines, usage and budgets are available as tools, and `elitea_ask` asks an agent a question and streams the answer back.
- Model discovery moved into the extension: the gateway's model list is fetched automatically, with an offline fallback.
