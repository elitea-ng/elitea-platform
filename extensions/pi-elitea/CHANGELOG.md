# Changelog

Each release of `pi-elitea-ng` has one entry. The newest entry must be for the
version in `package.json` (`scripts/ci/check-pi-elitea-release.mjs` fails the
pull request otherwise). `whats-new.json` is the short, user-facing list and is kept by hand.

## 0.3.1 - 2026-12-22

- Model calls carry a label for the Pi session (`X-Elitea-Client-Session`), so an administrator can see in the request log which session made a call. The label is Pi's random session id. If you named the session with `--session-id`, the label is another random id and not the name.
- A model takes its limits and price from the exact entry that the gateway serves. When the deployment states these ids, an equal name is no longer enough.

## 0.3.0 - 2026-12-21

- `elitea_ask` works against a real deployment. Before, it waited for messages that no server sends, so it ended with a timeout and no answer.
- Approvals, questions, output limits and MCP sign-ins of an agent run are answered in Pi. The dialog shows the agent, the tool, the arguments and the target. Nothing is approved without your choice; a run that waits is reported as parked, not as a failure.
- A second question to the same agent continues the conversation, also after `/resume` and `/fork`. `/elitea-chats` lists, resumes, shows and exports your conversations.
- `elitea_run` starts an agent in the background. A message arrives when the run ends or needs you, also after a restart of Pi. `/elitea-runs` lists, decides and stops runs, and the footer counts runs and unread notifications.
- Models show their real context window, output limit, price and image support, and `/thinking` offers the levels that the model accepts.
- `elitea_ask_resume` takes the conversation and answer ids instead of an address and a cursor.
- An address that you type at sign-in is kept for the next session, and a sign-in after the start of a session takes effect at the next turn.
- A default project is not saved as your choice, so your personal project is used as soon as it exists.
- Failed tool calls are marked as errors, Esc stops the request of a tool, and text from the server cannot send control sequences to the terminal.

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
