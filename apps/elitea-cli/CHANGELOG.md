# Changelog

Each release of the `elitea` command line has one entry. The newest entry must be
for the version in `package.json` (`scripts/ci/check-pi-elitea-release.mjs`, run
for this package, fails the pull request otherwise).

## 2.1.0 - 2026-12-25

- A pipeline can sign in with a personal access token: set `ELITEA_API_KEY` and `ELITEA_URL`. There is no flag for the key. The key is never printed, no session file is written, and a value that starts with `elitea_pat_` is hidden in every output. A key the deployment rejects exits with 3.
- `elitea agents export <dir>` writes one file per agent or pipeline, named by its key. A second run changes no file.
- `elitea agents validate <dir>` and `elitea agents diff <dir>` check the files with the deployment and write nothing. A problem is exit code 7, the new code for "refused".
- `elitea agents apply <dir>` writes drafts in dependency order and stops at the first refusal. `--dry-run`, `--adopt`, `--force`, `--allow-live` and `--yes` are options of the command line only. It never publishes and never deletes. These commands need a deployment of this release; an older one answers with exit code 4.
- `elitea agents apply` (also `--dry-run`) works only in a project that is named with `--project` or `.elitea/project.json`; in a terminal it names the project it would use and asks. With `ELITEA_API_KEY` set, all four `agents` commands need the project named, and an empty `--project` is refused.
- A key that Windows keeps for a device (`con`, `nul`, `com1`, ...) is exported as `_<key>.agent.md` and read back as the key. A change line in the output hides text that looks like a credential.
- A request that is answered with a redirect now fails. A credential is never sent on to the address of a redirect.

## 2.0.2 - 2026-12-25

- A chat has one id, its GUID, and a question names the chat only once. Nothing changes in what you type. This version needs a server with the final contract 2.0.

## 2.0.1 - 2026-12-25

- `elitea whoami` shows your own id as a GUID, in the text and in `--json`.

## 2.0.0 - 2026-12-23

- The version number is 2.0.0 because a server of client contract 2.0 refuses an older command line with "upgrade required". It is a plain release number now; `npm install -g @elitea-ng/cli@latest` installs it.
- Projects and agents are now named by their GUID, as the new Elitea release does. `--project`, `.elitea/project.json` and the agent of `elitea ask` take the GUID shown on the page of the project or the agent in the web app.
- The old numbers are no longer accepted. A project named by an old number (the `--project` flag, `.elitea/project.json` or a choice saved by an older version) is refused with a message that says how to choose the project again. The command never uses another project in its place.

## 0.2.0-beta.3 - 2026-12-23

- No change in what the commands do. The shared client core treats the ids of projects, chats and agents as opaque values, so it also takes the GUIDs of a later Elitea release.

## 0.2.0-beta.2 - 2026-12-22

- No change in what the commands do. The shared client core removes the trailing slashes of the deployment address in one pass.

## 0.2.0-beta.1 - 2026-12-22

- First version on npm: `@elitea-ng/cli`, a beta under the npm tag `beta`. The command stays `elitea`.
- A terminal that is killed at the moment it starts to refresh the sign-in no longer makes the next one wait and fail with "Another process is refreshing the sign-in".

## 0.1.0 - 2026-12-22

- First version, not published. `elitea login` (browser with PKCE and a loopback redirect, or `--no-browser` to paste the address the browser ends on), `elitea logout` (revokes on the server, then removes the session here), `elitea whoami`, `elitea token` (a fresh access token and nothing else on standard output, for tools that take a key from a helper command), `elitea ask <agent> <question>` and `elitea resume`.
- Sign-in, the token store with its cross-process lock, the API client and the event stream come from the shared client core that the Pi extension also uses, so two terminals that refresh at the same time do not end each other's session.
