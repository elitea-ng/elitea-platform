<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="brand/assets/logo/elitea-lockup-on-dark.svg">
    <img alt="Elitea AI" src="brand/assets/logo/elitea-lockup-on-light.svg" width="280">
  </picture>
</p>

<p align="center">
  The AI core your organisation runs itself.
</p>

<p align="center">
  <a href="https://elitea-ng.github.io/elitea-platform/">Documentation</a> ·
  <a href="https://elitea-ng.github.io/elitea-platform/getting-started/install">Install</a> ·
  <a href="https://github.com/elitea-ng/elitea-platform/releases">Releases</a> ·
  <a href="https://elitea-ng.github.io/elitea-platform/brand/">Brand guide</a> ·
  <a href="CONTRIBUTING.md">Contributing</a>
</p>

---

Elitea AI is the workspace where a company uses AI every day, and the gateway
that keeps that use under control. Teams chat, build agents and run pipelines
on web and desktop. Administrators set identity, roles, budgets and
guardrails in a separate Console.

It is platform-agnostic. Run it on-premises, in your cloud, or on one
machine. Connect the models and the AI gateway you already use. Integrate
the tools your teams already work in. You run the whole platform yourself,
on infrastructure you control. It is open source under the Apache-2.0
licence.

Agents are part of the story. They are not the whole story.

## Who it is for

- **Teams** that want one place for AI work, connected to their tools and
  their own documents, instead of a browser tab per person.
- **Platform and security teams** that must answer who used which model, at
  what cost, under which rules, and with what record.
- **Organisations** that cannot send prompts, credentials and records to a
  vendor cloud they do not control.

## The workspace: web and desktop at the centre

- **Chat** with models, agents, pipelines, toolkits and MCP servers, and
  build them inline, without leaving the conversation.
- **Agents and pipelines**: instructions, a model and tools, or a visual
  workflow that chains them into repeatable work.
- **Marketplace**: publish agents and pipelines for your organisation. Teams
  find approved work instead of rebuilding it.
- **Indexing** turns documents and connected sources into searchable vector
  indexes, so answers rest on your content.
- **DeepWiki and Inventory** turn a code repository into browsable
  documentation, or a queryable component graph.
- **Desktop local work**: open a folder on your computer. The desktop agent
  works in it, under your approval rules.
- **Your look**: a runtime brand pack sets the name, logo, colours and fonts
  without a rebuild.

## Enterprise identity and security

The controls a security team asks for first ship with the platform. They are
not an add-on edition.

- **SSO and provisioning**: sign in with OIDC or SAML 2.0. SCIM provisions
  users and groups. Groups can grant project access and administrator roles.
- **Narrow administrator roles**: six built-in roles split platform, project,
  model and security duties. No role can grant itself more power.
- **Break-glass access**: emergency access is approved, time-boxed and
  reviewed. A sealed one-time credential works when SSO is down.
- **Audit you can check**: a hash-chained audit trail with run step records.
  Verify the chain, and reconstruct what a run did.
- **Security signals**: 69 signal types cover identity, access, egress and
  agent behaviour. Signals carry no prompt content.
- **SIEM export**: send audit evidence and security signals to Splunk,
  Microsoft Sentinel, Datadog, Elastic or Google SecOps, over signed
  webhooks, OTLP or syslog, in OCSF, CEF or Splunk HEC format.

## One AI gateway

Model calls from agents, DeepWiki and Inventory pass through one gateway.
That gives the organisation one place to set policy, and one record of what
happened.

- **Budgets**: monthly ceilings per project and per member. The gateway
  refuses calls at the ceiling, and soft alerts warn before that.
- **Guardrails**: five built-in detector types check input and output. Six
  external adapters add Azure Content Safety, Bedrock Guardrails, Model
  Armor, Llama Guard, Presidio or your own HTTP service.
- **Allowlists and routing**: allow the models and MCP servers each project
  may use. Set rate limits and routing rules. Limit provider egress to
  approved hosts.
- **Tracing and logs**: OpenTelemetry traces follow a request from browser
  to provider. Each gateway request leaves a log record, with a content-free
  guardrail verdict.
- **Credential vault**: provider keys and toolkit credentials stay in a
  vault. Projects use them without seeing them. Some providers need no key
  at all, through workload identity.
- **Your providers, your gateway**: bring OpenAI, Anthropic, Azure OpenAI,
  Amazon Bedrock, Google Vertex AI or EPAM AI DIAL. Or point Elitea AI at
  Ollama, vLLM, or any OpenAI-compatible gateway you already run. Elitea AI
  calls them with credentials you store, under rules you set.

## Integrations on both sides

Elitea AI is built to be integrated. The named integrations, grouped:

| Group | Integrations |
|---|---|
| Engineering and delivery | GitHub, GitLab, Bitbucket, Azure DevOps, Jira, Confluence, Sonar, Postman, Kubernetes, Keycloak |
| Business and knowledge | Salesforce, ServiceNow, Slack, SharePoint, Figma, Aha!, Rally, Google Places, PowerPoint |
| Testing and quality | Xray, Zephyr Scale, Zephyr Enterprise, TestRail, qTest, TestIO, Report Portal, Carrier |
| Data and search | SQL databases, Elasticsearch, BigQuery, Azure AI Search, OpenAPI services, web search |
| Security and operations | Splunk, Microsoft Sentinel, Datadog, Elastic, Google SecOps, MCP, Argo CD, Helm |
| Models and gateways | OpenAI, Anthropic, Azure OpenAI, Amazon Bedrock, Google Vertex AI, EPAM AI DIAL, Ollama, vLLM, OpenAI-compatible gateways |

- **In the workspace**, toolkits connect the systems above, from Jira and
  GitHub to Salesforce and ServiceNow. The
  [toolkit catalogue](https://elitea-ng.github.io/elitea-platform/reference/toolkit-catalogue)
  lists every type. Toolkit credentials stay in the project vault.
- **Over MCP, both ways**: call your agents from Claude Code, Cursor or
  VS Code. Connect remote MCP servers as tools in Elitea AI. Nothing is
  exposed by default.
- **For operators**: audit and security records go to your SIEM. Signed
  webhooks trigger agents from GitHub, GitLab or your own systems, and report
  events back out. The same REST API powers the web app and your scripts,
  with OpenAPI documentation in the deployment.
- **For deployment**: two Helm charts install Elitea AI on Kubernetes, and
  Argo CD can manage it. The charts are listed on
  [Artifact Hub](https://artifacthub.io/packages/search?org=elitea-ng).
  First-party images and both charts are published to `ghcr.io/elitea-ng`
  and signed with cosign, with signed SLSA build provenance. Each image also
  carries a signed SBOM, one for each platform. The charts carry no SBOM.
  [Verify a release](https://elitea-ng.github.io/elitea-platform/deployment/verify-artifacts)
  before you run it.

## Clients

| Client | Where |
|---|---|
| Web | Every deployment serves it at `/app/`. The console is at `/console/`. The web image also serves the documentation at `/docs/`. |
| Desktop (macOS, Windows, Linux) | The same workspace, plus local work in your folders. Builds are attached to [releases](https://github.com/elitea-ng/elitea-platform/releases). The macOS build is signed and notarised. The Windows and Linux builds are not signed yet. |
| Mobile (iOS, Android) | An Expo app (`apps/elitea-mobile`). Connect it to a deployment by address or by connect link. |
| Command line | The `elitea` command (`apps/elitea-cli`). Install it with `npm install -g @elitea-ng/cli@beta`. Sign in, print a token, ask an agent, and keep agents and pipelines as files in Git. |

## Runs where your business runs

- **On-premises**: install the Helm chart on your own Kubernetes cluster.
  Manage it with Argo CD if you use GitOps. You bring PostgreSQL,
  S3-compatible object storage and an ingress controller.
- **In your cloud**: the same chart runs on managed Kubernetes. A worked
  example deploys on Google Cloud with GKE and Argo CD. Nothing in the
  platform needs a vendor cloud account.
- **On one machine**: the Compose stack runs the whole platform on one
  host, for evaluation and small teams.

Identity is platform-agnostic too: sign in through your OIDC or SAML
provider, and provision users and groups over SCIM.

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
