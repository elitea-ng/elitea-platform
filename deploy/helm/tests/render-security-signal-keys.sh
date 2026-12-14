#!/usr/bin/env bash
# render-security-signal-keys.sh — the security signal key bootstrap in the
# chart (ADR-0058 decision 7, E0.14c #2639).
#
# Asserts:
#   1. the script is run by CI (.github/workflows/helm-lint.yml) and Taskfile;
#   2. no template of the chart calls `lookup` (one exemption, below), and
#      two renders are byte-identical;
#   3. the rendered chart holds no key material: no base64 blob of a 32-byte
#      key, no PEM header, no JSON key file;
#   4. the Job carries the hook annotations of both dialects (Helm
#      pre-install,pre-upgrade; Argo CD PreSync), its ServiceAccount, Role and
#      RoleBinding come before it in both dialects, and each sync-wave equals
#      its hook weight;
#   5. the Role grants get and create on secrets and nothing else, get only
#      on the Secrets the Job handles;
#   6. existingSecret per group: that group is not created (not in the Job's
#      environment, not in the Role); with both set no Job, ServiceAccount,
#      Role or RoleBinding renders;
#   7. Main mounts its Secret (and the sink Secrets) and the gateway its
#      Secret, each optional: true, and the key file variables name files in
#      those mounts;
#   8. helm lint with values.schema.json accepts the keys and refuses an
#      unknown one; a bad sink name and a bad onFailure are refused;
#   9. onFailure reaches the tool (continue by default, abort when set);
#  10. the Job schedules where elitea-main does (main.nodeSelector,
#      affinity, tolerations), its deadline (600 s by default) leaves room
#      for scheduling and the image pull, an empty sink prefix means the
#      default, and the gateway group is created also with the gateway off.
#
# Usage: deploy/helm/tests/render-security-signal-keys.sh
# Needs: helm, yq. Run deploy/helm/elitea/build-deps.sh first.
set -euo pipefail

TESTS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$TESTS/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

for tool in "$HELM_BIN" yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-security-signal-keys.sh needs $tool on PATH" >&2; exit 2; }
done

BASE=(-n elitea -f "$TESTS/fixtures/features-off.yaml"
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)

render() { "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$CHART" "${BASE[@]}" "$@"; }

passed=0
fail() { echo "render-security-signal-keys: FAIL: $*" >&2; exit 1; }
ok() { passed=$((passed + 1)); echo "  ok: $*"; }

JOB=elitea-security-signal-key-bootstrap
# yq prints a separator (and an empty line) for every document it skips:
# keep the values only.
sel() { yq "select(.kind == \"$1\" and .metadata.name == \"$2\") | $3" "$4" | { grep -vE '^(---)?$' || true; }; }
count_kind() { sel "$1" "$JOB" .kind "$2" | grep -c . || true; }
job_env() { sel Job "$JOB" ".spec.template.spec.containers[0].env[] | select(.name == \"$1\") | .value" "$2"; }
role_names() { sel Role "$JOB" '.rules[] | select((.verbs | join(",")) == "get") | .resourceNames[]' "$1" | sort | tr '\n' ' ' | sed 's/ $//'; }
main_env() { sel ConfigMap elitea-main-config ".data.$1" "$2"; }
gateway_env() { sel Deployment elitea-llm-gateway ".spec.template.spec.containers[0].env[] | select(.name == \"$1\") | .value" "$2"; }

# 1. Wired into CI.
grep -q 'render-security-signal-keys.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run render-security-signal-keys.sh"
grep -q 'render-security-signal-keys.sh' "$REPO/Taskfile.yml" \
  || fail "Taskfile.yml does not run render-security-signal-keys.sh"
ok "the script is wired into helm-lint.yml and Taskfile.yml"

# 2. No template calls lookup; byte-identical renders.
# The whole chart, not only templates/securitySignals/ (E0 exit check, #2324):
# a key or Secret that a lookup reads elsewhere makes the render depend on the
# cluster just the same. A call is `lookup` followed by its first argument (a
# quoted API version, a variable or a parenthesis); a mention in a comment or
# a fail message is not one.
# The one exemption: templates/_scaling.tpl elitea.scaling.validateClusterAddons
# looks up the cluster-wide KEDA and custom-metrics objects only to REFUSE an
# install that would fight one this release does not own. It renders nothing,
# and under helm template and Argo CD the lookup returns nothing.
[ -d "$CHART/templates/securitySignals" ] || fail "templates/securitySignals/ is missing"
LOOKUP_CALL='\blookup[[:space:]]+["$(]'
grep -rqE "$LOOKUP_CALL" "$CHART/templates/_scaling.tpl" \
  || fail "the lookup scan found no call in templates/_scaling.tpl, its one known call site: the pattern stopped matching"
if grep -rnE "$LOOKUP_CALL" "$CHART/templates" | grep -v '^'"$CHART"'/templates/_scaling.tpl:'; then
  fail "a chart template calls lookup: the render must not depend on the cluster"
fi
ok "no chart template calls lookup (besides the cluster add-on refusal in _scaling.tpl)"

SINKS=(--set-string main.securitySignals.keys.sinkNames='siem-a\,archive')
render >"$TMP/default.yaml" 2>"$TMP/err" || { cat "$TMP/err" >&2; fail "the default render failed"; }
render >"$TMP/default2.yaml"
cmp -s "$TMP/default.yaml" "$TMP/default2.yaml" || fail "two default renders differ"
render "${SINKS[@]}" >"$TMP/sinks.yaml"
render "${SINKS[@]}" >"$TMP/sinks2.yaml"
cmp -s "$TMP/sinks.yaml" "$TMP/sinks2.yaml" || fail "two renders with sinks differ"
ok "two renders are byte-identical (defaults, and with operator sinks)"

# 3. No key material anywhere in the rendered chart.
for f in "$TMP/default.yaml" "$TMP/sinks.yaml"; do
  if grep -nE -- '-----BEGIN [A-Z ]*(PRIVATE|PUBLIC) KEY-----' "$f"; then fail "a PEM key header in $(basename "$f")"; fi
  # A 32-byte key in base64 is 43 characters and one '='.
  if perl -ne 'print "$.: $_" if m{(?<![A-Za-z0-9+/])[A-Za-z0-9+/]{43}=(?![A-Za-z0-9+/=])}' "$f" | grep .; then fail "a base64 blob of key length in $(basename "$f")"; fi
  # The JSON key files of internal/securitysignal/keys.
  if grep -nE '"(secret|private_key|public_key)"[[:space:]]*:' "$f"; then fail "a JSON key file in $(basename "$f")"; fi
  for data in hmac-key.json signing-key.json gateway-public-keys.json content-digest-key.json; do
    if yq "select(.kind == \"Secret\") | .data[\"$data\"], .stringData[\"$data\"]" "$f" | grep -vxE 'null|---' | grep -q .; then
      fail "the chart renders a Secret with $data"
    fi
  done
done
ok "the rendered chart holds no key material (no PEM, no 32-byte base64 blob, no JSON key file, no key Secret)"

# 4. Hooks in both dialects, RBAC before the Job.
[ "$(count_kind Job "$TMP/default.yaml")" = 1 ] || fail "the bootstrap Job does not render by default"
ann() { sel "$1" "$JOB" ".metadata.annotations[\"$2\"]" "$3"; }
[ "$(ann Job helm.sh/hook "$TMP/default.yaml")" = "pre-install,pre-upgrade" ] || fail "the Job is not a pre-install,pre-upgrade hook"
[ "$(ann Job argocd.argoproj.io/hook "$TMP/default.yaml")" = "PreSync" ] || fail "the Job is not an Argo CD PreSync hook"
ann Job helm.sh/hook-delete-policy "$TMP/default.yaml" | grep -q before-hook-creation || fail "the Job's delete policy has no before-hook-creation"
ann Job helm.sh/hook-delete-policy "$TMP/default.yaml" | grep -q hook-failed && fail "a failed Job is deleted: it must stay for kubectl logs"
job_w="$(ann Job helm.sh/hook-weight "$TMP/default.yaml")"
[ "$job_w" = "$(ann Job argocd.argoproj.io/sync-wave "$TMP/default.yaml")" ] || fail "the Job's sync-wave differs from its hook weight"
for kind in ServiceAccount Role RoleBinding; do
  [ "$(ann $kind helm.sh/hook "$TMP/default.yaml")" = "pre-install,pre-upgrade" ] || fail "$kind is not a pre-install,pre-upgrade hook"
  [ "$(ann $kind argocd.argoproj.io/hook "$TMP/default.yaml")" = "PreSync" ] || fail "$kind is not an Argo CD PreSync hook"
  w="$(ann $kind helm.sh/hook-weight "$TMP/default.yaml")"
  [ "$w" = "$(ann $kind argocd.argoproj.io/sync-wave "$TMP/default.yaml")" ] || fail "$kind: sync-wave differs from its hook weight"
  [ "$w" -lt "$job_w" ] || fail "$kind (weight $w) does not come before the Job (weight $job_w)"
done
ok "the Job and its RBAC are pre-install,pre-upgrade and PreSync hooks, RBAC first, the same order in both dialects"

# 5. The Role: get and create on secrets, nothing else.
rules="$(sel Role "$JOB" '.rules[] | [(.apiGroups | join(",")), (.resources | join(",")), (.verbs | join(","))] | join("|")' "$TMP/sinks.yaml" | sort)"
[ "$rules" = "$(printf '|secrets|create\n|secrets|get')" ] || fail "the Role grants more than get and create on secrets:
$rules"
[ "$(sel Role "$JOB" '.rules[] | select((.verbs | join(",")) == "create") | .resourceNames' "$TMP/sinks.yaml")" = "null" ] || fail "create carries resourceNames (Kubernetes ignores them for create)"
want_names="elitea-security-signal-gateway-keys elitea-security-signal-keys elitea-security-signal-sink-archive elitea-security-signal-sink-siem-a"
[ "$(role_names "$TMP/sinks.yaml")" = "$want_names" ] || fail "the Role's get names '$(role_names "$TMP/sinks.yaml")', want '$want_names'"
[ "$(sel RoleBinding "$JOB" '.subjects[0].name' "$TMP/default.yaml")" = "$JOB" ] || fail "the RoleBinding does not bind the Job's ServiceAccount"
[ "$(sel Job "$JOB" '.spec.template.spec.serviceAccountName' "$TMP/default.yaml")" = "$JOB" ] || fail "the Job does not run as its ServiceAccount"
ok "the Role grants get (on the Job's Secrets by name) and create on secrets, nothing else"

[ "$(job_env ELITEA_KEY_BOOTSTRAP_MAIN_SECRET "$TMP/sinks.yaml")" = elitea-security-signal-keys ] || fail "the Job does not create the main Secret by default"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_GATEWAY_SECRET "$TMP/sinks.yaml")" = elitea-security-signal-gateway-keys ] || fail "the Job does not create the gateway Secret by default"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_SINK_NAMES "$TMP/sinks.yaml")" = "siem-a,archive" ] || fail "the Job does not create the sink Secrets"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_SINK_SECRET_PREFIX "$TMP/sinks.yaml")" = elitea-security-signal-sink- ] || fail "the sink Secret prefix"
[ "$(sel Job "$JOB" '.spec.template.spec.containers[0].command[0]' "$TMP/default.yaml")" = /elitea-key-bootstrap ] || fail "the Job does not run /elitea-key-bootstrap"
[ "$(sel Job "$JOB" '.spec.template.spec.containers[0].securityContext.readOnlyRootFilesystem' "$TMP/default.yaml")" = true ] || fail "the Job's root filesystem is writable"
[ "$(sel Job "$JOB" '.spec.template.spec.securityContext.runAsNonRoot' "$TMP/default.yaml")" = true ] || fail "the Job may run as root"
[ "$(sel Job "$JOB" '.spec.template.spec.containers[0].resources.requests.cpu' "$TMP/default.yaml")" = 50m ] || fail "the Job's CPU request is not the Autopilot floor 50m"
[ "$(sel Job "$JOB" '.spec.template.spec.containers[0].resources.requests.memory' "$TMP/default.yaml")" = 64Mi ] || fail "the Job's memory request is not 64Mi (Autopilot floor 52Mi)"
[ "$(sel Job "$JOB" '.spec.backoffLimit' "$TMP/default.yaml")" -le 2 ] || fail "the Job's backoffLimit is not small"
[ "$(sel Job "$JOB" '.spec.activeDeadlineSeconds' "$TMP/default.yaml")" -ge 600 ] || fail "the Job's activeDeadlineSeconds leaves no room for the image pull"
ok "the Job runs the tool for every group, non-root, read-only, bounded"

# 6. existingSecret per group.
render "${SINKS[@]}" --set-string main.securitySignals.keys.main.existingSecret=ops-main-keys >"$TMP/main-existing.yaml"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_MAIN_SECRET "$TMP/main-existing.yaml")" = "" ] || fail "main.existingSecret: the Job still creates a main Secret"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_SINK_NAMES "$TMP/main-existing.yaml")" = "" ] || fail "main.existingSecret: the Job still creates sink Secrets"
[ "$(role_names "$TMP/main-existing.yaml")" = "elitea-security-signal-gateway-keys" ] || fail "main.existingSecret: the Role names '$(role_names "$TMP/main-existing.yaml")'"
render "${SINKS[@]}" --set-string main.securitySignals.keys.gateway.existingSecret=ops-gateway-keys >"$TMP/gateway-existing.yaml"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_GATEWAY_SECRET "$TMP/gateway-existing.yaml")" = "" ] || fail "gateway.existingSecret: the Job still creates a gateway Secret"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_MAIN_SECRET "$TMP/gateway-existing.yaml")" = elitea-security-signal-keys ] || fail "gateway.existingSecret: the main group is gone too"
case " $(role_names "$TMP/gateway-existing.yaml") " in *" ops-gateway-keys "*|*" elitea-security-signal-gateway-keys "*) fail "gateway.existingSecret: the Role still names a gateway Secret";; esac
render "${SINKS[@]}" --set-string main.securitySignals.keys.main.existingSecret=ops-main-keys \
  --set-string main.securitySignals.keys.gateway.existingSecret=ops-gateway-keys >"$TMP/both-existing.yaml"
for kind in Job ServiceAccount Role RoleBinding; do
  [ "$(count_kind $kind "$TMP/both-existing.yaml")" = 0 ] || fail "both existingSecret values set, but the $kind renders"
done
ok "existingSecret: no creation for that group; with both set no Job, ServiceAccount, Role or RoleBinding"

# 7. Optional mounts and the file variables.
vol() { sel Deployment "$1" ".spec.template.spec.volumes[] | select(.name == \"$2\") | $3" "$4"; }
mount() { sel Deployment "$1" ".spec.template.spec.containers[0].volumeMounts[] | select(.name == \"$2\") | $3" "$4"; }
for f in "$TMP/sinks.yaml" "$TMP/both-existing.yaml"; do
  case "$f" in *both*) ms=ops-main-keys gs=ops-gateway-keys;; *) ms=elitea-security-signal-keys gs=elitea-security-signal-gateway-keys;; esac
  [ "$(vol elitea-main security-signal-keys .secret.secretName "$f")" = "$ms" ] || fail "Main does not mount $ms"
  [ "$(vol elitea-main security-signal-keys .secret.optional "$f")" = true ] || fail "Main's key mount is not optional"
  [ "$(vol elitea-llm-gateway security-signal-keys .secret.secretName "$f")" = "$gs" ] || fail "the gateway does not mount $gs"
  [ "$(vol elitea-llm-gateway security-signal-keys .secret.optional "$f")" = true ] || fail "the gateway's key mount is not optional"
  [ "$(vol elitea-main security-signal-sink-keys '.projected.sources[].secret.optional' "$f" | sort -u)" = true ] || fail "a sink key source is not optional"
  [ "$(vol elitea-main security-signal-sink-keys '.projected.sources[].secret.name' "$f" | sort | tr '\n' ' ')" = "elitea-security-signal-sink-archive elitea-security-signal-sink-siem-a " ] \
    || fail "Main does not project both sink Secrets"
  [ "$(mount elitea-main security-signal-keys .readOnly "$f")" = true ] || fail "Main's key mount is writable"
  [ "$(mount elitea-llm-gateway security-signal-keys .readOnly "$f")" = true ] || fail "the gateway's key mount is writable"
done
[ "$(vol elitea-main security-signal-sink-keys .name "$TMP/default.yaml")" = "" ] || fail "a sink key volume renders without sinkNames"
main_dir="$(mount elitea-main security-signal-keys .mountPath "$TMP/sinks.yaml")"
sink_dir="$(mount elitea-main security-signal-sink-keys .mountPath "$TMP/sinks.yaml")"
gw_dir="$(mount elitea-llm-gateway security-signal-keys .mountPath "$TMP/sinks.yaml")"
[ "$(main_env ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE "$TMP/sinks.yaml")" = "$main_dir/hmac-key.json" ] || fail "HMAC key file not in the mount"
[ "$(main_env ELITEA_SECURITY_SIGNALS_SIGNING_KEY_FILE "$TMP/sinks.yaml")" = "$main_dir/signing-key.json" ] || fail "signing key file not in the mount"
[ "$(main_env ELITEA_SECURITY_SIGNALS_GATEWAY_PUBLIC_KEYS_FILE "$TMP/sinks.yaml")" = "$main_dir/gateway-public-keys.json" ] || fail "gateway public keys file not in the mount"
[ "$(main_env ELITEA_SECURITY_SIGNALS_SINK_KEYS_DIR "$TMP/sinks.yaml")" = "$sink_dir" ] || fail "sink keys dir is not the sink mount"
[ "$(main_env ELITEA_SECURITY_SIGNALS_SINK_NAMES "$TMP/sinks.yaml")" = "siem-a,archive" ] || fail "sink names"
[ "$(gateway_env ELITEA_SECURITY_SIGNALS_CONTENT_DIGEST_KEY_FILE "$TMP/sinks.yaml")" = "$gw_dir/content-digest-key.json" ] || fail "gateway digest key file not in the mount"
[ "$(gateway_env ELITEA_SECURITY_SIGNALS_GATEWAY_SIGNING_KEY_FILE "$TMP/sinks.yaml")" = "$gw_dir/signing-key.json" ] || fail "gateway signing key file not in the mount"
render --set-string main.securitySignals.keys.hmacKeyFile=/var/run/own/hmac.json >"$TMP/override.yaml"
[ "$(main_env ELITEA_SECURITY_SIGNALS_HMAC_KEY_FILE "$TMP/override.yaml")" = /var/run/own/hmac.json ] || fail "a key file override does not win"
ok "Main and the gateway mount their key Secrets with optional: true, and the key file variables name files in the mounts"

# 8. Schema and refusals.
"$HELM_BIN" lint "$CHART" "${BASE[@]}" "${SINKS[@]}" --set-string main.securitySignals.keys.main.existingSecret=ops-main-keys \
  --set main.securitySignals.keys.bootstrap.onFailure=abort >"$TMP/lint.out" 2>&1 || { cat "$TMP/lint.out" >&2; fail "helm lint refuses the key values"; }
refuses() { # refuses <what> <pattern> <args...>
  local what="$1" pattern="$2"; shift 2
  if render "$@" >"$TMP/refused.yaml" 2>"$TMP/refused.err"; then fail "the chart accepts $what"; fi
  grep -q -- "$pattern" "$TMP/refused.err" || { cat "$TMP/refused.err" >&2; fail "refusing $what does not name $pattern"; }
}
refuses "an unknown key under keys" "bogus" --set main.securitySignals.keys.bogus=1
refuses "an unknown key under keys.main" "secretName" --set-string main.securitySignals.keys.main.secretName=x
refuses "a bad onFailure" "onFailure" --set-string main.securitySignals.keys.bootstrap.onFailure=ignore
refuses "a sink name that is not a DNS label" "sinkNames" --set-string main.securitySignals.keys.sinkNames=Bad_Sink
refuses "a relative mount path" "mountPath" --set-string main.securitySignals.keys.main.mountPath=keys
refuses "a deadline too short for the image pull" "activeDeadlineSeconds" --set main.securitySignals.keys.bootstrap.activeDeadlineSeconds=60
if "$HELM_BIN" lint "$CHART" "${BASE[@]}" --set main.securitySignals.keys.bogus=1 >"$TMP/lint.out" 2>&1; then
  fail "helm lint accepts an unknown key"
fi
ok "helm lint accepts the keys; an unknown key, a bad onFailure, a bad sink name and a relative mount path are refused"

# 9. onFailure reaches the tool.
[ "$(job_env ELITEA_KEY_BOOTSTRAP_ON_API_FAILURE "$TMP/default.yaml")" = continue ] || fail "onFailure is not continue by default"
render --set-string main.securitySignals.keys.bootstrap.onFailure=abort >"$TMP/abort.yaml"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_ON_API_FAILURE "$TMP/abort.yaml")" = abort ] || fail "onFailure abort does not reach the tool"
ok "bootstrap.onFailure reaches the tool (continue by default, abort when set)"

# 10. Scheduling, deadline, empty prefix, gateway off.
render --set-string main.nodeSelector.pool=platform \
  --set 'main.tolerations[0].key=dedicated' --set 'main.tolerations[0].operator=Exists' --set 'main.tolerations[0].effect=NoSchedule' \
  --set-string 'main.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].key=kubernetes.io/arch' \
  --set-string 'main.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].operator=In' \
  --set-string 'main.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].values[0]=arm64' \
  >"$TMP/sched.yaml"
[ "$(sel Job "$JOB" '.spec.template.spec.nodeSelector.pool' "$TMP/sched.yaml")" = platform ] || fail "the Job ignores main.nodeSelector"
[ "$(sel Job "$JOB" '.spec.template.spec.tolerations[0].key' "$TMP/sched.yaml")" = dedicated ] || fail "the Job ignores main.tolerations"
[ "$(sel Job "$JOB" '.spec.template.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchExpressions[0].values[0]' "$TMP/sched.yaml")" = arm64 ] \
  || fail "the Job ignores main.affinity"
[ "$(sel Job "$JOB" '.spec.template.spec.nodeSelector' "$TMP/default.yaml")" = null ] || fail "the default Job has a nodeSelector"
render --set-string main.securitySignals.keys.sinks.secretPrefix= "${SINKS[@]}" >"$TMP/prefix.yaml" 2>"$TMP/prefix.err" \
  || { cat "$TMP/prefix.err" >&2; fail "an empty sinks.secretPrefix is refused"; }
[ "$(job_env ELITEA_KEY_BOOTSTRAP_SINK_SECRET_PREFIX "$TMP/prefix.yaml")" = elitea-security-signal-sink- ] || fail "an empty sinks.secretPrefix is not the default"
render --set llmGateway.enabled=false >"$TMP/no-gateway.yaml"
[ "$(job_env ELITEA_KEY_BOOTSTRAP_GATEWAY_SECRET "$TMP/no-gateway.yaml")" = elitea-security-signal-gateway-keys ] \
  || fail "with the gateway off the Job no longer creates the gateway keys a later gateway needs in the main Secret"
ok "the Job schedules where elitea-main does, an empty prefix is the default, and the gateway keys exist also with the gateway off"

echo "render-security-signal-keys: $passed checks passed"
