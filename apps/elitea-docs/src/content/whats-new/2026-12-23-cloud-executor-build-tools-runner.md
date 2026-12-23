---
date: 2026-12-23
---
## A cloud executor runner with Go, Rust, Node and pnpm, and a staging runbook

Each release now also publishes `elitea-workspace-runner-factory`, the cloud executor's workspace runner with Go, Rust, Node, npm and pnpm, so an agent in a cloud thread can build and test a project in those languages. The versions are the repository's own pins. It is opt-in: set `sandboxKubernetes.workspaceRuns.profile.image` to its digest. The chart's default stays the plain runner, and nothing changes for an install that keeps it. See [A runner with build tools](/deployment/cloud-executor-kubernetes#a-runner-with-build-tools).

A new runbook, [Cloud executor on GKE: staging runbook](/deployment/cloud-executor-staging), gives the exact chart values as a values file (`values-cloud-executor-gke.yaml`) that CI renders, the project host allowlist for GitHub and the Go, Rust and Node package hosts, the four switches and a list of checks. It says what is not yet verified on a real cluster.
