# Elitea command line: register the `elitea-cli` native client

Issue: #4283 (the coding-clients epic #4280). ADR-0065 covers the native sign-in.

What changed: the `elitea` command line (`apps/elitea-cli`) signs in with the same RFC 8252 browser flow as the Pi extension. It is a registered public client, `elitea-cli`. The server has no built-in clients, so a deployment that wants the browser sign-in registers it. The server itself needs no change.

Who is affected: deployments whose users will use the `elitea` command line, including its `elitea token` helper for Claude Code and Codex. A deployment that registers no native client keeps working; `elitea login` then says that the client has to be registered, and a personal access token still works for the same tools.

What to do:

1. Register the `elitea-cli` client (one admin row in the `native_clients` surface, or a `NATIVE_CLIENTS_PATH` file-layer entry): `client_id: "elitea-cli"`, `display_name: "Elitea CLI"`, `redirect_uris: ["http://127.0.0.1/oauth/callback"]`, `enabled: true`.
2. Run `elitea login --url <your deployment>` once to check that the browser sign-in completes.
