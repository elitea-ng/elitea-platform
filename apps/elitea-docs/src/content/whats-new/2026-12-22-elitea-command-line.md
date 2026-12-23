---
date: 2026-12-22
order: 5
---

## The `elitea` command line: sign in, get a token, ask an agent

There is now an `elitea` command for the terminal, in beta: `npm install -g @elitea-ng/cli@beta`. `elitea login` signs you in with the browser, `elitea token` prints a fresh access token for tools that take a key from a helper command (Claude Code's `apiKeyHelper` and Codex's `auth` command), and `elitea ask` asks an agent or pipeline a question and prints the answer. An admin registers the `elitea-cli` native client once per deployment. See the [Elitea command line](/integrations/apps/elitea-cli) page.
