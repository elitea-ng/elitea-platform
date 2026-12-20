# pi-elitea-ng

Elitea support for [Pi](https://pi.dev) (the agent harness): native RFC 8252 browser sign-in for development (not only a personal access token), automatic model discovery from the gateway, and the first full Elitea resource surface (toolkits, agents, pipelines, usage and budgets) — beyond local coding.

> **Status (M5).** Native sign-in, model discovery and the read tool surface are implemented and tested (PKCE, loopback, PAT fallback, gateway discovery, 8 tools, `/elitea-project`). `elitea_ask` and the session greeting land in M6–M7. Tracked in the [pi-elitea milestone](https://github.com/elitea-ng/elitea-platform/milestone/13) and the [ADR-0065](https://github.com/elitea-ng/elitea-docs/blob/main/docs/internal/03-architecture/adrs/adr-0065-native-pi-extension.mdx). The gateway bearer and browser flow are proven live (see #4172).

## Install

```bash
pi install npm:pi-elitea-ng
```

Or load the extension from a local checkout (used in development):

```bash
pi -e extensions/pi-elitea/index.ts
```

## Scope

- **Native sign-in** — `/login elitea` runs the deployment's RFC 8252 browser flow (`authorization code + PKCE, loopback redirect, rotating refresh tokens`). PAT fallback for headless/CI (`apiKey` in `~/.pi/agent/models.json` or `ELITEA_API_KEY`).
- **Automatic model discovery** — the gateway's `/llm/v1/models` is fetched on start, cached offline on failure.
- **Resource tools** — toolkits, agents and pipelines, usage and budgets, and the discovery document, all from the client-tagged subset of `api/openapi/v2.yaml`.

## Development

```bash
npm install
npm test           # tsx --test
npm run typecheck  # tsc --noEmit
npm pack --dry-run # package contents
```

## License

Apache-2.0
