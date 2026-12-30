#!/usr/bin/env bash
#
# The worker's KEDA autoscaling renders correctly, and refuses when it cannot
# work.
#
# WHAT THIS IS GUARDING AGAINST. This chart has already shipped an autoscaler
# that could not scale: the gateway's HPA named a metric the gateway never
# published, so enabling it produced ScalingActive=False and pinned the
# deployment at minReplicas with nothing anywhere saying so. Every check below
# is a way that could happen again.
#
# The sharpest is the second: a scaler pointed at a queue nobody serves reports
# ZERO lag, and zero lag scales the fleet DOWN. The failure looks like a
# healthy, quiet deployment while the backlog grows.
set -euo pipefail
# Every `helm template` here starts from the pre-S10 feature switches
# (fixtures/features-off.yaml: runtime, worker, vector, Qdrant, DeepWiki and
# Inventory off), prepended so that any values file or --set a render names
# wins; each render turns on what it tests. render-default-on.sh covers the
# shipped defaults.
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
_helm_bin="${HELM:-helm}"
helm() {
  if [ "${1:-}" = template ]; then shift; command "$_helm_bin" template -f "$FEATURES_OFF" "$@"
  else command "$_helm_bin" "$@"; fi
}
HELM=helm

CHART="deploy/helm/elitea"

BASE=(-f "$CHART/values-standalone.yaml"
      --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
      --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
      --set worker.enabled=true --set main.runtime.indexIngestDispatch.enabled=false --set-string main.runtime.indexIngestDispatch.commandStream=
      # Since S11 the connection budget counts the worker's AgentState pool at
      # its replica ceiling (10 x 8). A server with room to spare, so the guard
      # under test here is the autoscaler's and never the budget's.
      --set postgresql.maxConnections=600)
KEDA=(--api-versions keda.sh/v1alpha1)

failures=0
fail() { printf 'FAIL: %s\n' "$1" >&2; failures=$((failures + 1)); }
pass() { printf '  ok: %s\n' "$1"; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# ------------------------------------------------------- the capability guard
#
# `helm template` reports a fixed default API set, so KEDA is not served unless
# --api-versions supplies keda.sh/v1alpha1. That makes this checkable here in
# exactly the way it is checkable at install time.
#
# worker.autoscaling.source picks the scaler. `keda` needs KEDA and is refused
# without it: a ScaledObject that no controller reads scales nothing. `auto`
# (the default) takes KEDA when it is served, else a CPU HorizontalPodAutoscaler
# (templates/worker/hpa.yaml). `cpu` is always the HPA.
if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" --set worker.autoscaling.enabled=true \
    --set worker.autoscaling.source=keda >/dev/null 2>&1; then
  fail "source=keda rendered without keda.sh/v1alpha1 available; on a cluster with no KEDA this creates an object no controller ever reads"
else
  pass "source=keda is refused when the cluster does not serve keda.sh/v1alpha1"
fi
if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" --set worker.autoscaling.enabled=true \
    --set worker.autoscaling.source=fast >/dev/null 2>&1; then
  fail "an unknown worker.autoscaling.source rendered"
else
  pass "an unknown worker.autoscaling.source is refused"
fi

# Count the worker's scalers: kind of each object that targets elitea-worker.
worker_scalers() {
  yq eval-all 'select((.kind == "ScaledObject" or .kind == "HorizontalPodAutoscaler") and .metadata.name == "elitea-worker") | .kind + "/" + (.metadata.annotations."elitea.ai/autoscaling-source" // "")' "$1" | grep -v '^---$' | tr '\n' ' '
}
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" > "$work/auto-nokeda.yaml"
got=$(worker_scalers "$work/auto-nokeda.yaml")
if [ "$got" = "HorizontalPodAutoscaler/cpu " ]; then
  pass "the default (auto) without KEDA is a CPU HPA and no ScaledObject"
else
  fail "the default (auto) without KEDA renders '$got', want one CPU HPA (HorizontalPodAutoscaler/cpu)"
fi
hpa_bounds=$(yq eval 'select(.kind == "HorizontalPodAutoscaler" and .metadata.name == "elitea-worker") | (.spec.minReplicas | tostring) + "-" + (.spec.maxReplicas | tostring) + " " + .spec.scaleTargetRef.name' "$work/auto-nokeda.yaml" | grep -v '^---$')
if [ "$hpa_bounds" = "1-10 elitea-worker" ]; then
  pass "the CPU HPA scales elitea-worker 1-10"
else
  fail "the CPU HPA is '$hpa_bounds', want '1-10 elitea-worker'"
fi
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" > "$work/auto-keda.yaml"
got=$(worker_scalers "$work/auto-keda.yaml")
case "$got" in
  "ScaledObject/"*" ") case "$got" in *HorizontalPodAutoscaler*) fail "auto with KEDA renders a ScaledObject AND an HPA: '$got'";; *) pass "the default (auto) with KEDA is a ScaledObject and no CPU HPA";; esac ;;
  *) fail "the default (auto) with KEDA renders '$got', want one ScaledObject" ;;
esac
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.source=cpu > "$work/cpu-keda.yaml"
got=$(worker_scalers "$work/cpu-keda.yaml")
if [ "$got" = "HorizontalPodAutoscaler/cpu " ]; then
  pass "source=cpu is a CPU HPA even when KEDA is served"
else
  fail "source=cpu with KEDA renders '$got', want one CPU HPA"
fi

if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true >/dev/null 2>&1; then
  pass "autoscaling renders when KEDA is available"
else
  fail "autoscaling was refused even with keda.sh/v1alpha1 available; the guard rejects a valid deployment"
fi

# A values-file number is a float64 to Helm, and a bare quote printed one of a
# million or more as "1e+06", which KEDA cannot parse. --set would hand the
# chart an int64 and hide it, hence the file.
printf 'worker:\n  autoscaling:\n    activationLagThreshold: 1000000\n' > "$work/big.yaml"
# To a file, not `| grep -q`: under pipefail grep -q exiting at the first
# match can SIGPIPE helm and fail a render that printed the line.
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true -f "$work/big.yaml" \
  > "$work/big-render.yaml"
if grep -qF 'activationLagThreshold: "1000000"' "$work/big-render.yaml"; then
  pass "a values-file activationLagThreshold of 1000000 renders as an integer"
else
  fail "activationLagThreshold 1000000 from a values file did not render as \"1000000\""
fi
if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true \
    --set worker.autoscaling.activationLagThreshold=-1 >/dev/null 2>&1; then
  fail "a negative activationLagThreshold rendered"
else
  pass "a negative activationLagThreshold is refused"
fi

# ---------------------------------------------------------------- the trigger
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" \
  --set worker.autoscaling.enabled=true > "$work/on.yaml"

# Argo CD waits for a wave to be healthy before the next. A ScaledObject in an
# earlier wave than the Deployment it scales reconciles against a target that
# does not exist yet on a fresh install, reports Ready=False (Degraded), and the
# sync stops before the wave that would create the worker. Same wave or later.
so_wave=$(yq eval 'select(.kind == "ScaledObject") | .metadata.annotations."argocd.argoproj.io/sync-wave" // "0"' "$work/on.yaml" | grep -v '^---$' | head -1)
dep_wave=$(yq eval 'select(.kind == "Deployment" and .metadata.name == "elitea-worker") | .metadata.annotations."argocd.argoproj.io/sync-wave" // "0"' "$work/on.yaml" | grep -v '^---$' | head -1)
if [ -n "$so_wave" ] && [ -n "$dep_wave" ] && [ "$so_wave" -ge "$dep_wave" ]; then
  pass "the ScaledObject (wave $so_wave) is not in an earlier Argo CD wave than its Deployment (wave $dep_wave)"
else
  fail "the ScaledObject is in wave '$so_wave', before its Deployment's '$dep_wave': a fresh Argo CD install never creates the worker"
fi

# The scaler must watch the SAME stream and group the worker consumes. Read
# both out of the manifest and compare, rather than asserting a literal here:
# a literal in this file is a third place the names are written, and the point
# of the check is that there are not several.
worker_stream=$(grep -o '"nats_stream":"[^"]*"' "$work/on.yaml" | head -1 | cut -d'"' -f4)
worker_consumer=$(grep -o '"nats_consumer":"[^"]*"' "$work/on.yaml" | head -1 | cut -d'"' -f4)
scaler_stream=$(awk '/type: nats-jetstream/{f=1} f && /^ *stream:/{gsub(/.*stream: "|"/,""); print; exit}' "$work/on.yaml")
scaler_consumer=$(awk '/type: nats-jetstream/{f=1} f && /^ *consumer:/{gsub(/.*consumer: "|"/,""); print; exit}' "$work/on.yaml")

if [ -n "$worker_stream" ] && [ "$worker_stream" = "$scaler_stream" ]; then
  pass "the scaler watches the stream the worker pulls from"
else
  fail "the scaler watches stream '$scaler_stream' but the worker pulls from '$worker_stream'; a scaler on the wrong stream reports zero lag, which scales the fleet DOWN"
fi
if [ -n "$worker_consumer" ] && [ "$worker_consumer" = "$scaler_consumer" ]; then
  pass "the scaler watches the durable consumer the worker binds"
else
  fail "the scaler watches consumer '$scaler_consumer' but the worker binds '$worker_consumer'"
fi

# The command bus lives in the NATS chart's RUNTIME account; the scaler's
# /jsz?acc= query names it, and any other account reads as zero lag.
scaler_account=$(awk '/type: nats-jetstream/{f=1} f && /^ *account:/{gsub(/.*account: "|"/,""); print; exit}' "$work/on.yaml")
if [ "$scaler_account" = "RUNTIME" ]; then
  pass "the scaler reads the RUNTIME account's /jsz"
else
  fail "the scaler reads account '$scaler_account', not RUNTIME (nats.config.merge.accounts); it would see zero lag"
fi

# Consumer LAG (num_pending), not a pending-entries count.
if grep -q 'lagThreshold:' "$work/on.yaml" && ! grep -q 'pendingEntriesCount:' "$work/on.yaml"; then
  pass "the trigger measures consumer lag"
else
  fail "the trigger does not measure JetStream consumer lag"
fi
# KEDA's metric is num_pending + num_ack_pending (v2.10..v2.21 getMaxMsgLag),
# so the default threshold is one replica's in-flight share.
want_lag=$(grep -o '"delivery_max_concurrency":[0-9]*' "$work/on.yaml" | head -1 | cut -d: -f2)
got_lag=$(awk '/type: nats-jetstream/{f=1} f && /^ *lagThreshold:/{gsub(/.*lagThreshold: "|"/,""); print; exit}' "$work/on.yaml")
if [ -n "$want_lag" ] && [ "$got_lag" = "$want_lag" ]; then
  pass "the default lagThreshold is one replica's delivery_max_concurrency ($got_lag)"
else
  fail "lagThreshold is '$got_lag', want delivery_max_concurrency '$want_lag' (KEDA counts pulled-but-unacked work too)"
fi
if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true \
     --set-string worker.autoscaling.lagThreshold=500 >/dev/null 2>&1; then
  fail "a lagThreshold above one replica's in-flight capacity rendered"
else
  pass "a lagThreshold above one replica's in-flight capacity is refused"
fi
# An explicit 0 is not "unset": `default` would swap it for the default
# threshold without a word, so it is refused with its own message.
for zero in "--set worker.autoscaling.lagThreshold=0" "--set-string worker.autoscaling.lagThreshold=0" "--set worker.autoscaling.lagThreshold=-1"; do
  # shellcheck disable=SC2086 # the flag and its value are two words on purpose
  if out=$(helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true \
       $zero 2>&1 >/dev/null); then
    fail "lagThreshold below 1 ($zero) rendered"
  elif grep -q 'lagThreshold .* must be at least 1' <<<"$out"; then
    pass "lagThreshold below 1 ($zero) is refused with a clear message"
  else
    fail "lagThreshold below 1 ($zero) was refused, but not by the lower-bound guard: $out"
  fi
done
# The HA fallback builds <server_name>.<endpoint host>: only the headless
# service has those pod DNS names.
if grep -qE 'natsServerMonitoringEndpoint: "elitea-nats-headless\.[^"]+:8222"' "$work/on.yaml"; then
  pass "the scaler reads the headless NATS service (per-node /jsz on a cluster)"
else
  fail "the scaler's endpoint is not the headless NATS service; on the HA cluster KEDA cannot reach the consumer leader by name"
fi
if grep -qE 'natsServerMonitoringEndpoint: "[^"]+:8222"' "$work/on.yaml"; then
  pass "the scaler reads the NATS monitoring port"
else
  fail "the scaler names no NATS monitoring endpoint"
fi
if grep -q 'kind: TriggerAuthentication' "$work/on.yaml"; then
  fail "a TriggerAuthentication renders; the jsz endpoint takes no credential and none may be handed to the scaler"
else
  pass "no credential is handed to the scaler"
fi

# --------------------------------------------------------- replicas ownership
#
# The Deployment must NOT carry `replicas` while KEDA owns it. A value there is
# rewritten by every `helm upgrade`, so the fleet snaps back and KEDA scales it
# out again — a burst of terminations at each deploy, each waiting out an
# in-flight agent execution.
worker_replicas=$(awk '/^# Source: elitea\/templates\/worker\/deployment.yaml/{f=1} f && /^ *replicas:/{print; exit} f && /^# Source:/ && !/worker\/deployment/{exit}' "$work/on.yaml")
if [ -z "$worker_replicas" ]; then
  pass "the worker Deployment omits replicas while KEDA owns it"
else
  fail "the worker Deployment still sets '$worker_replicas' with autoscaling on; every helm upgrade would fight the autoscaler"
fi

# The CPU HPA owns the Deployment too: no `replicas:` there either.
worker_replicas_cpu=$(awk '/^# Source: elitea\/templates\/worker\/deployment.yaml/{f=1} f && /^ *replicas:/{print; exit} f && /^# Source:/ && !/worker\/deployment/{exit}' "$work/auto-nokeda.yaml")
if [ -z "$worker_replicas_cpu" ]; then
  pass "the worker Deployment omits replicas while the CPU HPA owns it"
else
  fail "the worker Deployment sets '$worker_replicas_cpu' while the CPU HPA owns it"
fi

helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=false > "$work/off.yaml"
worker_replicas_off=$(awk '/^# Source: elitea\/templates\/worker\/deployment.yaml/{f=1} f && /^ *replicas:/{print; exit} f && /^# Source:/ && !/worker\/deployment/{exit}' "$work/off.yaml")
if [ -n "$worker_replicas_off" ]; then
  pass "the worker Deployment sets replicas when autoscaling is off"
else
  fail "the worker Deployment omits replicas even with autoscaling off; it would default to 1 with no way to raise it"
fi
if [ -n "$(worker_scalers "$work/off.yaml")" ]; then
  fail "a worker autoscaler renders with autoscaling disabled: $(worker_scalers "$work/off.yaml")"
else
  pass "no ScaledObject and no HPA render with autoscaling off"
fi

# ------------------------------------------------------------ the route guard
if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" \
     --set worker.autoscaling.enabled=true \
     --set worker.runtime.natsConsumer=elitea-index-worker-v1 >/dev/null 2>&1; then
  fail "a stream/durable pair outside the contract rendered; the scaler and the worker would watch a durable nobody pulls"
else
  pass "a stream/durable pair outside the contract is refused"
fi

# ------------------------------------------------- the scale-down policy (#4844)
#
# Each pod removed drains for up to shutdown_timeout_millis and then drops the
# turns still running, so the fleet gives pods up slowly, and the cluster
# autoscaler does not pack nodes by moving a worker pod.
policy_check() {
  # $1 file, $2 label
  if grep -qF 'selectPolicy: Min' "$1" \
     && tr -d '\n' < "$1" | grep -qE 'selectPolicy: Min +policies: +- type: Pods +value: 1 +periodSeconds: 60 +- type: Percent +value: 25 +periodSeconds: 60'; then
    pass "$2: scale-down gives up 1 pod and 25 percent per 60 s, the stricter of the two"
  else
    fail "$2: the scale-down policy is missing or not the default (1 pod, 25 percent, 60 s, selectPolicy Min)"
  fi
}
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true > "$work/sd-keda.yaml"
policy_check "$work/sd-keda.yaml" "ScaledObject"
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" --set worker.autoscaling.enabled=true --set worker.autoscaling.source=cpu > "$work/sd-cpu.yaml"
policy_check "$work/sd-cpu.yaml" "HPA"
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true \
  --set worker.autoscaling.scaleDownMaxPods=3 --set worker.autoscaling.scaleDownMaxPercent=50 \
  --set worker.autoscaling.scaleDownPeriodSeconds=120 > "$work/sd-set.yaml"
if tr -d '\n' < "$work/sd-set.yaml" | grep -qE 'type: Pods +value: 3 +periodSeconds: 120 +- type: Percent +value: 50 +periodSeconds: 120'; then
  pass "the scale-down values follow worker.autoscaling.scaleDown*"
else
  fail "the scale-down policy does not follow worker.autoscaling.scaleDown*"
fi
for bad in scaleDownMaxPods=0 scaleDownMaxPercent=0 scaleDownMaxPercent=101 scaleDownPeriodSeconds=0 scaleDownPeriodSeconds=1801; do
  if helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" "${KEDA[@]}" --set worker.autoscaling.enabled=true \
       --set "worker.autoscaling.$bad" >/dev/null 2>&1; then
    fail "worker.autoscaling.$bad rendered; a policy that removes nothing or everything is refused"
  else
    pass "worker.autoscaling.$bad is refused"
  fi
done
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" > "$work/evict.yaml"
if [ "$(grep -c 'cluster-autoscaler.kubernetes.io/safe-to-evict: "false"' "$work/evict.yaml")" = 1 ]; then
  pass "the worker pod is marked not safe to evict by default, once"
else
  fail "the worker pod does not carry exactly one safe-to-evict=false annotation by default"
fi
helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" --set worker.safeToEvict=true > "$work/evict-on.yaml"
if grep -q 'safe-to-evict' "$work/evict-on.yaml" && ! grep -q 'safe-to-evict: "false"' "$work/evict-on.yaml"; then
  fail "worker.safeToEvict=true still marks the pod not safe to evict"
else
  pass "worker.safeToEvict=true leaves the annotation out"
fi
# The grace period must outlast the drain (elitea.scaling.validateGrace): the
# refusal names the setting that is too small and what runs inside it.
if out=$(helm template --api-versions cert-manager.io/v1 ac "$CHART" "${BASE[@]}" --set worker.terminationGracePeriodSeconds=30 2>&1); then
  fail "a grace period shorter than the drain plus 15 s rendered"
elif printf '%s' "$out" | grep -q 'worker.terminationGracePeriodSeconds is 30'; then
  pass "a grace period shorter than shutdown_timeout_millis/1000 + 15 is refused by name"
else
  fail "the grace refusal does not name worker.terminationGracePeriodSeconds: $out"
fi

if [ "$failures" -ne 0 ]; then
  printf '\n%d check(s) failed.\n' "$failures" >&2
  exit 1
fi
printf '\nAll worker autoscaling checks passed.\n'
