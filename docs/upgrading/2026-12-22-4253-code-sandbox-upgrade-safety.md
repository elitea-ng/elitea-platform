# Code sandboxes on Kubernetes: restart of elitea-main, new images, new values (#4253)

What changed: #4253 added Code sandboxes for Kubernetes clusters of every kind, including GKE Autopilot, under `sandboxKubernetes.code`. This note covers what an upgrade does to an installation that does not use them.

- **elitea-main restarts when its Helm configuration changes.** The Deployment now carries a `checksum/config` annotation computed from the main ConfigMap, so a change to `main.env` or the derived runtime configuration rolls the pods. The annotation is new, so the first upgrade to this release restarts elitea-main once, even when nothing else about your values changed. Plan for that single rollout like any other.
- **New images.** The release publishes the Code runner images and the sandbox supervisor image from the same pipeline as the other services. Installations that pin images by digest in values pick them up only when they set them.
- **`sandboxKubernetes.code` is off by default** (`code.enabled: false`). Nothing is rendered and no Pod, Service, Certificate or NetworkPolicy changes until you turn it on.
- **Profiles you wrote yourself behave as before.** A supervisor profile that does not name `image_pull_policy` uses `Never`, as before. One without `startup_timeout_seconds` keeps the original fixed waits and Pod deadlines. An empty `node_selector` is refused unless the profile sets `allow_empty_node_selector: true`. The output harvester of skill scripts keeps its original, smaller requests and limits unless the profile sets `expanded_harvester_resources: true`. The profiles the chart renders from `sandboxKubernetes.code` state all four themselves.

Who is affected: everyone who runs the chart gets the one-time elitea-main restart. Operators who turn on `sandboxKubernetes.code` need the steps below.

What to do:

- Expect one rolling restart of elitea-main on this upgrade.
- Before you set `sandboxKubernetes.code.enabled: true`, set `sandboxKubernetes.supervisor.profiles: []`, and create every Secret you list in `code.imagePullSecrets` in both the execution and the preparation namespace. See [Code sandboxes on Kubernetes](/deployment/code-sandboxes-kubernetes).
- With `code.certManager.enabled: true`, restart the supervisor (`kubectl -n <namespace> rollout restart deployment/elitea-sandbox-supervisor`) within `renewBefore` of each certificate renewal. It copies its certificates when it starts and does not reload them.
