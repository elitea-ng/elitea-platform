# Pi: register the `pi-extension` native client (pi-elitea-ng)

Issue: #4173 (the pi-elitea milestone). ADR-0065 covers the native sign-in.

What changed: Elitea's native authorization server serves the Pi extension, `pi-elitea-ng`, as a registered public client. The extension signs in with `/login elitea` — an RFC 8252 browser flow — instead of a personal access token.

Who is affected: deployments that ship the Pi extension. An existing deployment that registers no native client keeps working on a PAT; the extension's browser flow needs one admin row per deployment.

What to do:

1. Register the `pi-extension` client (one admin row in the `native_clients` surface, or a `NATIVE_CLIENTS_PATH` file-layer entry): `client_id: "pi-extension"`, `display_name: "Pi"`, `redirect_uris: ["http://127.0.0.1/oauth/callback"]`, `enabled: true`. The id is 3–64 characters (lower-case letters, digits, `.`, `_` or `-`, starting with a letter or digit); `pi` alone is refused.
2. Restart or reload the extension so the login flow picks it up.
3. `/login elitea` to check the browser sign-in completes.
