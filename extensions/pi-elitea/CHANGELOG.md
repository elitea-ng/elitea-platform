# Changelog

Each release of `pi-elitea-ng` has one entry. The newest entry must be for the
version in `package.json` (`scripts/ci/check-pi-elitea-release.mjs` fails the
pull request otherwise). `whats-new.json` is the short, user-facing list and is kept by hand.

## 2.0.3 - 2026-12-25

- A request that is answered with a redirect now fails, and the credential is never sent on to the address of a redirect. Nothing else changes.

## 2.0.2 - 2026-12-25

- A chat has one id, its GUID, and a question or a decision names the chat only once. Nothing changes in what you type. This version needs a server with the final contract 2.0.

## 2.0.1 - 2026-12-25

- People and the participants of a chat have GUIDs too. A chat that an older version remembered for a session is not continued: the next question starts a new one, and `/elitea-chats` still finds the old one.

## 2.0.0 - 2026-12-23

- The version number is 2.0.0 because a server of client contract 2.0 refuses an older version of this extension. Nothing else about the version line changes.
- Projects, agents, chats, skills and toolkits are now named by their GUID, as the new Elitea release does. `elitea_ask`, `elitea_run`, `elitea_get_agent`, `elitea_get_pipeline`, `/elitea-ask`, `/elitea-chats`, `/elitea-project` and `--elitea-project` take the GUID that the tools and the web app show.
- The old numbers are no longer accepted. A project named by an old number (the `--elitea-project` flag, `.elitea/project.json` or a choice saved by an older version) is refused with a message that says how to choose the project again, and no other project is used in its place. Background runs saved with an old project number are dropped, and the skills cache of a project is written again on the next `/elitea-skill sync`.

## 0.4.6 - 2026-12-23

- No change in what the extension does today. The ids of projects, chats, agents and skills are opaque values, so the extension also takes the GUIDs of a later Elitea release.

## 0.4.5 - 2026-12-23

- `/elitea-skill publish` no longer stops at "the server kept the existing skill". It asks the server first whether a skill of that name exists. If one does, Pi shows when it was created and offers Cancel, "Create duplicate as <name>" (the first free `-2`, `-3`, ...) or Replace. Replace overwrites the skill in place, keeps its id, and saves the old text as a version named `before-import-<date>-<time>` that you restore from Versions in the web app; it is offered only when you may change the skill and its current version is not published. Several skills of one name give a list to pick the target from. If the skill changed after you looked, Pi shows the current state and asks again. If the check cannot be made, Pi says so and the server asks after the upload. In print and JSON mode nothing is sent and nothing is replaced: the answer names the conflict and the three choices.

## 0.4.4 - 2026-12-22

- No change in what the extension does. The shared client core it carries removes the trailing slashes of the deployment address in one pass.

## 0.4.3 - 2026-12-22

- No change in what the extension does. The shared client core it carries has a fix in the session file lock, which Pi does not use.

## 0.4.2 - 2026-12-22

- No change in what the extension does. Sign-in, the API client, the project resolver and the event stream moved into one shared client core (`libs/ts/elitea-client-core` in the repository) that has no Pi imports, so the `elitea` command line can use the same code. The package carries a copy of it under `src/core`, made when the package is built, so `pi install npm:pi-elitea-ng` needs nothing more than before.

## 0.4.1 - 2026-12-22

- `/login elitea` no longer ends with "local model state could not be synchronized", and the models load after it. Pi asks for the saved model list first; without one the extension answered with an error, which also stopped every later refresh. The list is now saved, so the next start of Pi has the models at once.
- When a skill cannot be published because it has no icon of its own, Pi says so, gives the web address of the skill, where an icon can be added, and lists what else has to be fixed. Pi cannot set an icon.

## 0.4.0 - 2026-12-22

- `elitea_artifact_put` uploads a file, or the files of a glob, to a bucket of the project, and `elitea_artifact_get` downloads an object into the working directory. Pi asks you first when a file is outside the working directory, when Pi does not trust the project, or when the project comes from the repository's binding file; in print and JSON mode such a call is refused. A download never leaves the working directory, never writes through a symbolic link, and does not replace a file unless asked; replacing a file, and writing under `.git`, `.pi`, `.elitea`, `.claude`, `.github` or onto an instruction or package file, also ask you first. A glob does not match hidden files. The server stores an upload under a key it chooses, not under the file name: the result names the key.
- A repository can name its project in `.elitea/project.json` (`{"version": 1, "project_id": 42}`), and `pi --elitea-project <id>` names it for one run. The order is: a choice made in the session, the flag, the repository file, your saved choice, your personal project. The file is read only when Pi trusts the project, it holds a project id and never an address (a sign-in or deployment address in it is ignored), and a file that is wrong or names a project you cannot use stops the tools instead of falling back to another project. `/elitea-project bind` writes the file after you confirm; a switch in a bound repository applies to the session and leaves your saved choice alone.
- `/elitea-skill sync` writes the project's skills to a cache that Pi loads as skills; `/elitea-skill status` lists them; `/elitea-skill publish <path>` imports a local SKILL.md into the project, with a confirmation before anything is sent, and stops there. Publishing to the public catalog is a separate choice, `/elitea-skill publish <path> --public`, which validates the skill and asks again, naming who can see it afterwards. A skill that was written in another project is written only while this project trusts its current revision, so neither its instructions nor its scripts reach Pi before that. Files are checked against the server's digests, nothing is made executable, and before each start the files and the trust of the skills of other projects are checked again.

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
