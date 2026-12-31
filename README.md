<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/assets/logo/elitea-lockup-on-dark.svg">
    <img alt="Elitea AI" src="brand/assets/logo/elitea-lockup-on-light.svg" width="280">
  </picture>
</p>

<p align="center">
  The AI platform your company owns and controls.
</p>

<p align="center">
  <a href="https://elitea-ng.github.io/elitea-platform/">Documentation</a> ·
  <a href="https://elitea-ng.github.io/elitea-platform/getting-started/install">Install</a> ·
  <a href="https://github.com/elitea-ng/elitea-platform/releases">Releases</a> ·
  <a href="https://elitea-ng.github.io/elitea-platform/brand/">Brand guide</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

Elitea AI is the workspace where your teams use AI every day, on web and
desktop. One AI gateway, SSO, roles, guardrails and audit keep that work
under your control. Your data stays in your deployment. It leaves only for
the model providers and the tools you connect.

It is platform-agnostic. Run it on-premises, in your cloud, or on one
machine. Connect the models and the AI gateway you already use. Integrate
the tools your teams already work in. Open source, Apache-2.0.

## What teams get done

- **Support summaries**: escalations grouped by cause, with ticket counts
  and owners, ready for the operations review.
- **Test cases from tickets**: Jira tickets and acceptance criteria become
  numbered test cases, including edge cases.
- **Code documentation**: DeepWiki turns a repository into browsable
  documentation. Inventory answers what depends on what.
- **Release notes**: merged pull requests become customer-ready notes.

Teams chat, build agents and run pipelines in one workspace. Pipelines also
run on a schedule, and agents wake on a heartbeat. A webhook from GitHub,
GitLab or your own systems can start both. The Marketplace shares agents
across the organisation.

## Agent governance

- Every agent has a registry record with business and technical owners and a risk level.
- Riskier agents need a second person's approval before publishing.
- Sensitive actions pause for a human.
- Emergency stop, rollback to the last good release, and a record of every step.

## Identity, security and the gateway

- **SSO and provisioning**: OIDC or SAML 2.0, SCIM for users and groups,
  six built-in administrator roles, approved break-glass access.
- **Audit you can check**: a hash-chained trail with run step records,
  exported to Splunk, Microsoft Sentinel, Datadog, Elastic or Google SecOps.
- **One AI gateway**: budgets per project and member, guardrails,
  model and MCP allowlists, egress limits, OpenTelemetry tracing, and a
  credential vault. Bring OpenAI, Anthropic, Azure OpenAI, Amazon Bedrock
  or Google Vertex AI, or point Elitea AI at Ollama, vLLM, or any
  OpenAI-compatible gateway you already run.

## Integrations

| Group | Integrations |
|---|---|
| Engineering | GitHub, Jira, Confluence, GitLab |
| Business | Salesforce, ServiceNow, Slack, SharePoint |
| Testing | Xray, Zephyr Scale, TestRail, qTest |
| Data | Elasticsearch, BigQuery, SQL databases, OpenAPI services |
| Security and ops | Splunk, Datadog, Microsoft Sentinel, MCP |
| Models | OpenAI, Anthropic, Azure OpenAI, Amazon Bedrock |

[See all integrations](https://elitea-ng.github.io/elitea-platform/reference/toolkit-catalogue).
Over MCP, call your agents from Claude Code, Cursor or VS Code, and connect
remote MCP servers as tools. Nothing is exposed by default.

## Get started

| I want to… | Start here |
|---|---|
| Try Elitea on one machine | [Install Elitea](https://elitea-ng.github.io/elitea-platform/getting-started/install) |
| Run it in production | [Deployment overview](https://elitea-ng.github.io/elitea-platform/deployment/overview), then [Install with Helm](https://elitea-ng.github.io/elitea-platform/deployment/helm-install) |
| Work on the code | [Set up a development environment](https://elitea-ng.github.io/elitea-platform/development/overview) |

The web app is at `/app/`, the Console at `/console/`, and the
documentation ships in every deployment at `/docs/`. Desktop builds for
macOS, Windows and Linux are attached to
[releases](https://github.com/elitea-ng/elitea-platform/releases).

## For developers

Architecture rules for contributors and coding agents are in
[`AGENTS.md`](AGENTS.md). Read [CONTRIBUTING.md](CONTRIBUTING.md) and the
[Code of Conduct](CODE_OF_CONDUCT.md) before you open a change.

| Path | What's there |
|---|---|
| `services/` | Go: `elitea-main` (API and browser edge), `elitea-scheduler`, `elitea-llm-gateway`, `elitea-subapp-host`, `elitea-egress-proxy`. Rust: the agent worker and the DeepWiki, Inventory, vector, code-runner and document-extractor engines |
| `apps/` | `elitea-web` (web app and console), `elitea-docs` (documentation site), `elitea-desktop`, `elitea-mobile`, `elitea-cli` (the `elitea` command) |
| `libs/` | Shared Go, Rust and TypeScript libraries and the protobuf contracts |
| `deploy/` | Compose stacks, the Helm charts (`oci://ghcr.io/elitea-ng/charts/elitea` and `oci://ghcr.io/elitea-ng/charts/elitea-sandbox-runtime`), Argo CD and kind recipes |
| `brand/` | The brand guide sources ([`BRAND.md`](brand/BRAND.md)) and the brand manifests (`brand/elitea/`, `brand/sample/`) |

Report security issues as described in [SECURITY.md](SECURITY.md). Do not put
vulnerability details in a public issue.

## License

[Apache License 2.0](LICENSE)
