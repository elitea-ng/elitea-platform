# Wave 7W: Opt-In GKE Autopilot Warm `gvisor` Balloon + Image Pre-Pull Pod (2026-12-23)

## Business Behavior

Provides an opt-in (`sandboxAutopilotWarmup.enabled: false` by default) Helm workload that keeps a warm gVisor node provisioned on GKE Autopilot and pre-pulls digest-pinned sandbox runner images onto it without relying on a `DaemonSet` (which is kept as `sandboxImageWarmup` for static node pools).

- **Taken from existing chart conventions:**
  - Digest-pinned (`@sha256:[a-f0-9]{64}`) `/bin/sleep infinity` pre-pull containers, DNS-label validation, unique image names, `automountServiceAccountToken: false`, `enableServiceLinks: false`, restricted Pod Security context, and deny-all `NetworkPolicy` (not ending in `-netpol`) matching `deploy/helm/elitea/templates/sandbox/image-warmup.yaml`.
  - Strict `tolerations` schema validation (maps only, keys `key|operator|value|effect`, all strings, `Equal|Exists`, `Exists` forbids value, `Equal` requires key, valid effects, max 16) matching `deploy/helm/elitea/templates/sandbox/_code-profiles.tpl`, hardened to also reject explicit empty-string `operator`/`effect` and keyless `Exists` tolerations.
  - `runtimeClassName` DNS-subdomain validation matching `deploy/helm/elitea/templates/sandbox/kubernetes-boundary.yaml:95` (`<= 253` chars, allowing dotted names such as `gvisor.runsc`).
  - `imagePullSecrets` DNS-label validation (max 8 string entries), merged and deduplicated with global `image.pullSecrets`.
- **Deliberately not ported / not added:**
  - No `DaemonSet` replacement (`sandboxImageWarmup` stays untouched and coexists with distinct names and labels; only one release per namespace may enable `sandboxAutopilotWarmup`).
  - No automatic enabling of `sandboxKubernetes.code` or Code execution (warm-up is strictly optional capacity/image preparation).
  - No cluster-scoped `PriorityClass` mutation when `priorityClass.create: false` (binds operator-supplied `priorityClass.name` only; operators must ensure it carries a negative `value` and `preemptionPolicy: Never`).
  - No `Namespace` creation when `sandboxAutopilotWarmup.namespace` overrides `.Release.Namespace` (operator pre-creates the namespace and any referenced pull Secrets).
  - Zero Rust, Go, Web, CI-logic, or database migration changes.

## Changed Paths

- `deploy/helm/elitea/values.yaml` (additive `sandboxAutopilotWarmup` block at lines 9777-9829, right after `sandboxImageWarmup`)
- `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml` (new Helm template, 393 lines: `PriorityClass`, `Deployment/elitea-sandbox-autopilot-warmup`, deny-all `NetworkPolicy/elitea-sandbox-autopilot-warmup`)
- `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (new executable render & fail-closed validation suite)
- `.github/workflows/helm-lint.yml` (1 additive line registering `render-sandbox-autopilot-warmup.sh` beside `render-sandbox-code.sh`)
- `apps/elitea-docs/src/content/docs/deployment/code-sandboxes-kubernetes.mdx` (additive GKE Autopilot warm-node section at EOF)
- `services/elitea-worker-rust/docs/source-mapping/w7w-autopilot-sandbox-warmup-20261223.md` (this file)
- `services/elitea-worker-rust/docs/source-mapping/README.md` (one row added)

## Verification & Tests (Counts and Skips)

All checks ran locally inside the worktree with Helm `v4.1.0` and Python 3 + PyYAML after `bash deploy/helm/elitea/build-deps.sh`. Only `render-sandbox-autopilot-warmup.sh` enables `sandboxAutopilotWarmup`; the other 9 shared render suites run with `sandboxAutopilotWarmup.enabled: false` to prove default-off non-regression.

| Command | Mode | Result |
| --- | --- | --- |
| `helm lint deploy/helm/elitea` | default-off | PASS (`1 chart(s) linted, 0 chart(s) failed`; expected `funcMap fail` INFO lines for unprovided operator values) |
| `bash deploy/helm/tests/render-sandbox-autopilot-warmup.sh` | **enabled + off/null** | PASS (6 render scenarios incl. default-off & `null`, dotted `runtimeClassName`, deduplicated pullSecrets, `value: null` with `create: false`, long-namespace hash collision avoidance + 43 fail-closed refusal checks; **skipped:** `kubeconform` not on PATH) |
| `bash deploy/helm/tests/render-pod-security.sh` | default-off non-regression | PASS (`45 containers checked, OK`, 0 skipped) |
| `bash deploy/helm/tests/render-service-account-tokens.sh` | default-off non-regression | PASS (6 sub-checks: 193 assertions across defaults, all-features, and 3 escape hatches, plus 1 BYO SA check; 0 skipped) |
| `bash deploy/helm/tests/render-network-policies.sh` | default-off non-regression | PASS (5 profiles, 8 composed installs, 5 worker egress cases, guard refusals, monitoring scraper check; `all NetworkPolicy checks passed`, 0 skipped) |
| `bash deploy/helm/tests/render-gke-budget.sh` | default-off non-regression | PASS (steady state `3650m`/`8192Mi`, peak `3900m`/`8704Mi`, GCS guards, Autopilot `50m`/`52Mi` minimum check OK; 0 skipped) |
| `bash deploy/helm/tests/render-default-on.sh` | default-off non-regression | PASS (`all checks pass`, 0 skipped) |
| `bash deploy/helm/tests/render-sandbox-code.sh` | default-off non-regression | PASS (`Sandbox code profile and main auto-rollout rendering checks passed`, 0 skipped) |
| `bash deploy/helm/tests/render-sandbox-kubernetes.sh` | default-off non-regression | PASS (`Kubernetes sandbox and optional Python preparation rendering checks passed`; **skipped:** `promtool tests skipped (set PROMTOOL to a promtool binary)`) |
| `bash deploy/helm/tests/render-external-secrets.sh` | default-off non-regression | PASS (`render-external-secrets: OK`, 0 skipped) |
| `bash deploy/helm/tests/render-sync-waves.sh` | default-off non-regression | PASS (4 renders, 5 negative-wave Secret mounts checked each; `sync waves: ok`, 0 skipped) |

## Performance / Durability / Resilience / Security

### Performance
- **Mechanism:** `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:313-374` (`strategy.type: Recreate`, `terminationGracePeriodSeconds: 1`, `imagePullPolicy: IfNotPresent`, container 0 `balloonResources` defaulting to `1000m`/`1Gi`, containers 1+ `secondaryResources` defaulting to `50m`/`64Mi`, both emitted as `requests == limits` for `Guaranteed` QoS and zero Argo CD drift); `deploy/helm/elitea/values.yaml:9804-9821` (`priorityClass.value: -10`, `preemptionPolicy: Never`, Autopilot `1:1`–`1:6.5` CPU:memory guidance).
- **Proving test:** `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (scenarios 2 and 5 verify `Guaranteed` `requests == limits`, `terminationGracePeriodSeconds: 1`, `strategy: Recreate`, `imagePullPolicy: IfNotPresent`, and `priorityClass.value: -10` / `-1000000` with `preemptionPolicy: Never`).
- **Measured result:** Default-off adds `0m`/`0Mi` to steady state (`render-gke-budget.sh`: `3650m`/`8192Mi` unchanged). Enabled default renders 1 replica holding `1000m`/`1Gi` + `50m`/`64Mi` per additional image. Note that `strategy: Recreate` briefly drops all warm replicas during template updates when `replicas > 1`.

### Durability
- **Mechanism:** Declarative Kubernetes `Deployment`, `PriorityClass` (when `priorityClass.create: true`), and `NetworkPolicy` with distinct `app.kubernetes.io/component: sandbox-autopilot-warmup` labels and collision-free release-scoped `PriorityClass` naming (`elitea-sandbox-warmup-<release-namespace>`, switching to `elitea-sandbox-warmup-<trunc32>-<sha256-8>` when longer than 63 chars) at `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:180-186,290-392`. Equal `requests` and `limits` prevent Autopilot admission mutation drift under Argo CD. `PriorityClass.value` is immutable in Kubernetes on upgrade (documented in `values.yaml` and `code-sandboxes-kubernetes.mdx`).
- **Proving test:** `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (scenario 2 checks exact `requests == limits`, release-scoped `PriorityClass` name, and selector/label parity; scenario 3 proves coexistence with `sandboxImageWarmup.enabled=true`; scenario 4 proves `priorityClass.create=false` with `value: null` omits `PriorityClass` and binds `priorityClassName`; scenario 6 proves two 52-char namespaces differing only at the suffix produce distinct valid `<= 63`-char `PriorityClass` names).
- **Measured result:** Deterministic single render output; zero state stored outside Kubernetes objects; zero DB changes.

### Resilience
- **Mechanism:** Bounded fail-closed Helm template guards in `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:1-288`:
  - `sandboxAutopilotWarmup: null` safely renders nothing; non-bool `enabled` and unknown keys on top-level, `priorityClass`, `images[*]`, and resource maps fail closed (`autopilot-warmup.yaml:1-16,161-168,215-224,242-246`).
  - `replicas` integer `1..=16`, `namespace` DNS label excluding `default`, `kube-*`, `sandboxKubernetes.executionNamespace`, and `sandboxKubernetes.preparation.namespace` (`autopilot-warmup.yaml:31-39`).
  - `runtimeClassName` DNS subdomain (`<= 253` chars, fallback `sandboxKubernetes.runtimeClass.name`, else `"gvisor"`).
  - `nodeSelector` `<= 16` entries with validated Kubernetes label keys and values (empty admitted for Autopilot).
  - `tolerations` `<= 16` strict string-only maps; explicit empty `operator`/`effect` rejected; `operator: Exists` requires non-empty `key` and forbids `value`.
  - `imagePullSecrets` `<= 8` DNS labels, merged and deduplicated with global `image.pullSecrets` (`autopilot-warmup.yaml:136-160`).
  - `priorityClass.name` refuses reserved `system-*` prefix for both `create: true` and `create: false` (`autopilot-warmup.yaml:188-190`); `priorityClass.value` integer `-1000000..-1` when `create: true` or non-null (`autopilot-warmup.yaml:194-205`).
  - Separate CPU (`50m`–`64`, cores `<= 3` decimals or millicores) and memory (`52Mi`–`256Gi`, integer `Ki`/`Mi`/`Gi`/`Ti` converted to exact KiB) bounds (`autopilot-warmup.yaml:248-287`).
- **Proving test:** `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (43 `refuse` cases verifying non-zero exit and exact field-named error text).
- **Measured result:** 43/43 invalid configurations refused at render time before reaching the cluster.

### Security
- **Mechanism:**
  - Digest pinning: `^[^[:space:]@]+@sha256:[a-f0-9]{64}$` at `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:232`.
  - Restricted Pod Security & least privilege: `automountServiceAccountToken: false` (mitigating the Pod's default `serviceAccountName` of `$ns/default`), `enableServiceLinks: false`, `hostNetwork: false`, `hostPID: false`, `hostIPC: false`, `runAsNonRoot: true`, `runAsUser: 10001`, `runAsGroup: 10001`, `seccompProfile.type: RuntimeDefault`, `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`, `capabilities.drop: ["ALL"]`, no volumes (`deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:327-368`).
  - Namespace isolation: refuses `default`, `kube-*`, `executionNamespace`, and `preparation.namespace` (`autopilot-warmup.yaml:37-39`).
  - Priority isolation: refuses `system-*` `PriorityClass` names (`autopilot-warmup.yaml:188-190`) and enforces `value` `-1000000..-1` with `preemptionPolicy: Never`.
  - Network isolation: deny-all `NetworkPolicy/elitea-sandbox-autopilot-warmup` (`policyTypes: ["Ingress", "Egress"]`, `ingress: []`, `egress: []`, non-`-netpol` name) at `autopilot-warmup.yaml:377-392`. Additive union with any permissive `podSelector: {}` policy in the same namespace is documented in `values.yaml` and `code-sandboxes-kubernetes.mdx`.
- **Proving test:** `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (enabled assertions + 43 refusal cases). Shared `render-pod-security.sh`, `render-service-account-tokens.sh`, and `render-network-policies.sh` verify default-off non-regression.
- **Measured result:** Zero SA tokens mounted, zero host namespaces, zero writable rootfs, zero Linux capabilities, zero allowed ingress/egress, zero mutable image refs, zero duplicate `imagePullSecrets`.

## Recovery Guarantees (§2)

This change adds an optional, stateless warm-node balloon `Deployment` with zero request-handling, tool-execution, or persistence responsibility.

| Component | Phase | Guarantee | Enforcing code | Proving evidence |
| --- | --- | --- | --- | --- |
| Sandbox supervisor (Kubernetes) | Pre-execution node warm-up (pod evicted / preempted by Code Pod) | **I — Idempotent retry** (Kubernetes `Deployment` controller recreates the preemptible `/bin/sleep infinity` Pod on a newly provisioned gVisor node; Code Pods are never blocked or preempted) | `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:290-332` (`priorityClass.value: -10`, `preemptionPolicy: Never`, `strategy: Recreate`, `terminationGracePeriodSeconds: 1`) | `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (unit render proof only; live GKE preemption deferred) |
| Sandbox supervisor (Kubernetes) | Invalid warmup Helm values | **F — Typed failure** (Helm render fails closed with explicit field-named error before cluster mutation) | `deploy/helm/elitea/templates/sandbox/autopilot-warmup.yaml:1-288` | `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` (43 refusal cases) |

Main, Worker, NATS, PostgreSQL, LLM gateway, and Web/browser execution phases are untouched.

## Real-Browser Evidence & Fixtures

- **Real-browser evidence:** None in this wave. This is a Helm-only infrastructure chart change with zero Web, API, Worker, or Main runtime changes. Live disposable-stack / GKE Autopilot E2E verification (confirming actual preemption latency, node warm-up, image pull caching, and Argo CD zero-drift sync) runs in the next phase.
- **Fixtures:** All test fixtures are synthetic inline YAML/JSON generated inside a temporary directory by `deploy/helm/tests/render-sandbox-autopilot-warmup.sh` using placeholder `@sha256:` digests (`registry.example/...`). No database rows or credentials were used.

## Follow-Ups

- Install `kubeconform` (already pinned in `.github/workflows/helm-lint.yml`) to execute the strict Kubernetes 1.30 schema check inside `render-sandbox-autopilot-warmup.sh` locally / in CI.
- Run `render-sandbox-kubernetes.sh` with `PROMTOOL` installed in CI (already wired in `.github/workflows/helm-lint.yml`) to cover the skipped promtool alert evaluation step.
- Verify on a live disposable GKE Autopilot cluster in the next phase:
  - `Guaranteed` QoS acceptance with zero Autopilot field mutation / Argo CD drift.
  - Default-priority (`0`) Code Pod preempting the `-10` balloon pod within `terminationGracePeriodSeconds: 1` and launching from the pre-pulled image cache.
  - Operator pre-creation of custom `sandboxAutopilotWarmup.namespace` and all merged `imagePullSecrets` when overriding defaults, and absence of permissive `podSelector: {}` `NetworkPolicy` objects in that namespace.
