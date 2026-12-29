<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/assets/logo/elitea-lockup-on-dark.svg">
    <img alt="Elitea AI" src="brand/assets/logo/elitea-lockup-on-light.svg" width="280">
  </picture>
</p>

<p align="center">
  The open platform for building, running and sharing AI agents, pipelines and toolkits.
</p>

<p align="center">
  <a href="https://elitea-ng.github.io/elitea-platform/">Documentation</a> ·
  <a href="https://elitea-ng.github.io/elitea-platform/getting-started/install">Install</a> ·
  <a href="https://github.com/elitea-ng/elitea-platform/releases">Releases</a> ·
  <a href="https://elitea-ng.github.io/elitea-platform/brand/">Brand guide</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

Elitea AI brings chat, agents, pipelines, toolkits and platform administration
into one workspace. You run the workspace yourself. You choose the models.
You hold the credentials and the data.

- **Chat** with models, agents, pipelines, toolkits and MCP servers, and build them inline.
- **Agents and pipelines**: instructions, a model and tools, or a visual workflow that chains them.
- **Toolkits and MCP servers** connect Jira, GitHub, Confluence and many more, with credentials kept in a vault.
- **Indexing** turns documents and sources into vector indexes, so answers rest on your content.
- **DeepWiki and Inventory** turn a code repository into browsable documentation or a queryable component graph.
- **Governance**: one LLM gateway with budgets, request logs and guardrails. Sign in with SSO (OIDC or SAML). Control access with roles. Read the audit trail.
- **Your look**: a runtime brand pack sets the name, logo, colours and fonts without a rebuild.

## Clients

| Client | Where |
|---|---|
| Web | Every deployment serves it at `/app/`. The console is at `/console/`. The web image also serves the documentation at `/docs/`. |
| Desktop (macOS, Windows, Linux) | A Tauri app with a local agent. Builds are attached to [releases](https://github.com/elitea-ng/elitea-platform/releases). The macOS build is signed and notarised. The Windows and Linux builds are not signed yet. |
| Mobile (iOS, Android) | An Expo app (`apps/elitea-mobile`). Connect it to a deployment by address or by connect link. |
| Command line | The `elitea` command (`apps/elitea-cli`). Install it with `npm install -g @elitea-ng/cli@beta`. Sign in, print a token, ask an agent, and keep agents and pipelines as files in Git. |

## Get started

| I want to… | Start here |
|---|---|
| Try Elitea on one machine | [Install Elitea](https://elitea-ng.github.io/elitea-platform/getting-started/install) |
| Run it in production | [Production deployment overview](https://elitea-ng.github.io/elitea-platform/deployment/overview), then [Install with Helm](https://elitea-ng.github.io/elitea-platform/deployment/helm-install) |
| Work on the code | [Set up a development environment](https://elitea-ng.github.io/elitea-platform/development/overview) |
| Use or build on the brand | [Brand guide](https://elitea-ng.github.io/elitea-platform/brand/) ([`llms.txt`](https://elitea-ng.github.io/elitea-platform/brand/llms.txt) for agents) |

The whole platform on one machine, from a clone, with [podman](https://podman.io/):

```bash
deploy/scripts/standalone-stack.sh certs   # once: local mTLS material
deploy/scripts/standalone-stack.sh build   # images from source
deploy/scripts/standalone-stack.sh up      # migrations, roles and the worker's identity included
open http://localhost:8084/app/
```

[Run the standalone stack](https://elitea-ng.github.io/elitea-platform/development/standalone-stack)
covers seeding a real model, the overlays and the `check` command.

## What's in this repository

| Path | What's there |
|---|---|
| `services/` | Go: `elitea-main` (API and browser edge), `elitea-scheduler`, `elitea-llm-gateway`, `elitea-subapp-host`, `elitea-egress-proxy`. Rust: the agent worker and the DeepWiki, Inventory, vector, code-runner and document-extractor engines |
| `apps/` | `elitea-web` (web app and console), `elitea-docs` (documentation site), `elitea-desktop`, `elitea-mobile`, `elitea-cli` (the `elitea` command) |
| `libs/` | Shared Go, Rust and TypeScript libraries and the protobuf contracts |
| `deploy/` | Compose stacks, the Helm charts (`oci://ghcr.io/elitea-ng/charts/elitea` and `oci://ghcr.io/elitea-ng/charts/elitea-sandbox-runtime`), Argo CD and kind recipes |
| `brand/` | The brand guide sources ([`BRAND.md`](brand/BRAND.md)) and the brand manifests (`brand/elitea/`, `brand/sample/`) |

Architecture rules for contributors and coding agents are in [`AGENTS.md`](AGENTS.md).
First-party images and both charts are published to `ghcr.io/elitea-ng`. The
release workflow signs each one with cosign. It also attaches signed SLSA build
provenance. Each image also carries a signed SBOM, one for each platform. The
charts carry no SBOM
([verify a release](https://elitea-ng.github.io/elitea-platform/deployment/verify-artifacts)).
The charts are listed on [Artifact Hub](https://artifacthub.io/packages/search?org=elitea-ng).

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md).
Report security issues as described in [SECURITY.md](SECURITY.md). Do not put vulnerability details in a public issue.

## License

[Apache License 2.0](LICENSE)
