#!/usr/bin/env bash
# render-break-glass.sh — the chart never creates or holds a sealed
# break-glass credential (ADR-0059 decision 5, "Path 2"; story R2.6a, #2520).
#
# A sealed credential is issued by an operator, in the workload, with
# `elitea-main break-glass issue`, and printed once. It must never be in a
# Kubernetes Secret, a ConfigMap, a Helm release or GitOps history, and the
# chart must never run the command for anybody. This renders the chart in the
# shapes the other render tests use and fails on:
#
#   * a Job or CronJob (or any Pod template) whose command or arguments run
#     `break-glass` or name a sealed credential;
#   * a Secret or ConfigMap whose name or keys name break-glass or a sealed
#     credential;
#   * anything, including base64-decoded Secret data, that has the shape of a
#     credential (`bg_<24 hex>.<64 hex>`).
#
# It also checks the notice webhook (story R2.5b, #2598): its URL is a
# credential, so main.breakGlass.noticeWebhook mounts an existing Secret's
# keys as secretKeyRef variables of Main, and a plain URL value fails the
# render.
#
# Usage: deploy/helm/tests/render-break-glass.sh
# Needs: helm, python3 with PyYAML. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
FEATURES_OFF="$REPO/deploy/helm/tests/fixtures/features-off.yaml"
command -v helm >/dev/null 2>&1 || { echo "render-break-glass.sh needs helm on PATH" >&2; exit 2; }

work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT

standalone=(-f "$FEATURES_OFF" -f "$CHART/values-standalone.yaml" --namespace platform
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true
  --set main.runtime.indexIngestDispatch.enabled=false --set-string main.runtime.indexIngestDispatch.commandStream=)

helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" > "$work/standalone.yaml"
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" --set worker.enabled=true > "$work/worker.yaml"

cat > "$work/check.py" <<'PY'
import base64, re, sys, yaml

CREDENTIAL = re.compile(r'bg_[0-9a-fA-F]{24}\.[0-9a-fA-F]{64}')
NAMES = re.compile(r'break[-_.]?glass|sealed[-_.]?credential', re.IGNORECASE)
failures = []

def strings(value):
    if isinstance(value, dict):
        for k, v in value.items():
            yield str(k)
            yield from strings(v)
    elif isinstance(value, list):
        for v in value:
            yield from strings(v)
    elif value is not None:
        yield str(value)

def pod_specs(doc):
    spec = doc.get('spec') or {}
    if doc.get('kind') == 'Pod':
        yield spec
    template = spec.get('template') or (spec.get('jobTemplate') or {}).get('spec', {}).get('template')
    if template:
        yield template.get('spec') or {}

rendered = 0
for path in sys.argv[1:]:
    for doc in yaml.safe_load_all(open(path)):
        if not doc:
            continue
        rendered += 1
        kind, name = doc.get('kind', ''), (doc.get('metadata') or {}).get('name', '')
        where = f'{path.rsplit("/", 1)[-1]}: {kind}/{name}'
        for text in strings(doc):
            if CREDENTIAL.search(text):
                failures.append(f'{where} holds a sealed credential')
        if kind in ('Secret', 'ConfigMap'):
            keys = list((doc.get('data') or {}).keys()) + list((doc.get('stringData') or {}).keys())
            if NAMES.search(name) or any(NAMES.search(k) for k in keys):
                failures.append(f'{where} is a {kind} for break-glass')
            for key, value in (doc.get('data') or {}).items():
                if kind == 'Secret':
                    try:
                        decoded = base64.b64decode(str(value)).decode('utf-8', 'replace')
                    except Exception:
                        continue
                    if CREDENTIAL.search(decoded):
                        failures.append(f'{where} key {key} holds a sealed credential')
        for spec in pod_specs(doc):
            for container in (spec.get('initContainers') or []) + (spec.get('containers') or []):
                argv = ' '.join(str(x) for x in (container.get('command') or []) + (container.get('args') or []))
                if NAMES.search(argv) or re.search(r'\bbreak-glass\b', argv):
                    failures.append(f'{where} container {container.get("name")} runs break-glass: {argv}')
        if kind in ('Job', 'CronJob') and NAMES.search(name):
            failures.append(f'{where} is a Job for break-glass')

if rendered < 20:
    failures.append(f'premise: only {rendered} documents rendered')
if failures:
    print('\n'.join('FAIL: ' + f for f in failures), file=sys.stderr)
    sys.exit(1)
print(f'ok: {rendered} rendered documents hold no sealed credential, no break-glass Job and no break-glass Secret')
PY
python3 "$work/check.py" "$work/standalone.yaml" "$work/worker.yaml"

# The renderer must catch what it looks for: a Secret with a credential in
# it, and a Job that runs the command, both fail.
cat > "$work/negative.yaml" <<'YAML'
apiVersion: v1
kind: Secret
metadata: {name: emergency}
stringData:
  credential: bg_0123456789abcdef01234567.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
---
apiVersion: batch/v1
kind: Job
metadata: {name: issue}
spec:
  template:
    spec:
      containers:
        - name: main
          command: [elitea-main, break-glass, issue, --user, "1"]
YAML
for n in $(seq 1 20); do printf -- '---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: filler-%s}\n' "$n" >> "$work/negative.yaml"; done
if python3 "$work/check.py" "$work/negative.yaml" 2>/dev/null
then
  echo "FAIL: the negative fixture was not caught" >&2
  exit 1
fi
echo "ok: the checks catch a credential in a Secret and a Job that runs break-glass"

# The notice webhook (ADR-0059 R2.5b, #2598). Its URL carries the
# receiver's token, so it is a credential: the chart takes a reference to an
# existing Secret and mounts both values (the URL and the signing secret) as
# secretKeyRef environment variables of Main; a plain URL value is refused by
# the schema, and an allowlist without the Secret is refused by the template.
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" > "$work/webhook-off.yaml"
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" \
  --set main.breakGlass.noticeWebhook.existingSecret=bg-notice-webhook \
  --set main.breakGlass.noticeWebhook.egressAllowlist=10.20.0.0/16 > "$work/webhook.yaml"

cat > "$work/webhook.py" <<'PY'
import sys, yaml

def main_env(path):
    for doc in yaml.safe_load_all(open(path)):
        if doc and doc.get('kind') == 'Deployment' and doc['metadata']['name'].endswith('main'):
            for container in doc['spec']['template']['spec']['containers']:
                if container['name'].endswith('main'):
                    return {e['name']: e for e in container.get('env') or []}
    sys.exit(f'FAIL: {path}: no Main container rendered')

failures = []
off = main_env(sys.argv[1])
for name in off:
    if name.startswith('ELITEA_BREAK_GLASS_NOTICE_WEBHOOK'):
        failures.append(f'without the Secret reference the chart still sets {name}')
on = main_env(sys.argv[2])
for name, key in (('ELITEA_BREAK_GLASS_NOTICE_WEBHOOK_URL', 'url'),
                  ('ELITEA_BREAK_GLASS_NOTICE_WEBHOOK_SECRET', 'signing-secret')):
    entry = on.get(name)
    ref = ((entry or {}).get('valueFrom') or {}).get('secretKeyRef') or {}
    if not entry or 'value' in entry or ref.get('name') != 'bg-notice-webhook' or ref.get('key') != key \
            or ref.get('optional'):
        failures.append(f'{name} is not a required secretKeyRef to bg-notice-webhook/{key}: {entry}')
allow = on.get('ELITEA_BREAK_GLASS_NOTICE_WEBHOOK_EGRESS_ALLOWLIST') or {}
if allow.get('value') != '10.20.0.0/16':
    failures.append(f'the egress allowlist is not set: {allow}')
if failures:
    print('\n'.join('FAIL: ' + f for f in failures), file=sys.stderr)
    sys.exit(1)
print('ok: the notice webhook is mounted from the Secret reference only')
PY
python3 "$work/webhook.py" "$work/webhook-off.yaml" "$work/webhook.yaml"

refused() {
  local what="$1" want="$2"; shift 2
  if helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" "$@" > /dev/null 2> "$work/refused.txt"; then
    echo "FAIL: the chart rendered $what" >&2
    exit 1
  fi
  if ! grep -q -- "$want" "$work/refused.txt"; then
    echo "FAIL: the refusal of $what does not say '$want':" >&2
    cat "$work/refused.txt" >&2
    exit 1
  fi
  echo "ok: the chart refuses $what"
}
refused "a plain webhook URL value" "url" \
  --set main.breakGlass.noticeWebhook.existingSecret=bg-notice-webhook \
  --set-string main.breakGlass.noticeWebhook.url=https://hooks.invalid/T0KEN
refused "a plain webhook URL value without a Secret" "url" \
  --set-string main.breakGlass.noticeWebhook.url=https://hooks.invalid/T0KEN
refused "an egress allowlist without the Secret reference" "egressAllowlist is set without existingSecret" \
  --set main.breakGlass.noticeWebhook.egressAllowlist=10.20.0.0/16

# The source range of the sealed sign-in page (ADR-0059 R2.7c, #2601). Main
# resolves the client address through the trusted proxy list, so a range
# without global.trustedProxyCidrs is refused: behind an ingress it would admit
# or refuse everyone. The range reaches Main's container only, as one
# comma-separated variable, never the shared ConfigMap or another workload.
# values-standalone.yaml carries a Form document with trusted_proxy_cidrs;
# Main merges that list with the variable, so the refusal cases drop it.
refused "a sealed source range without any trusted proxy list" \
  "main.breakGlass.sealedSourceCidrs is set but global.trustedProxyCidrs is empty" \
  --set 'main.fileConfig.authConfig.document.trusted_proxy_cidrs=null' \
  --set 'main.breakGlass.sealedSourceCidrs={10.40.0.0/24}'
refused "a sealed source range that is not a CIDR" "sealedSourceCidrs" \
  --set 'global.trustedProxyCidrs={10.0.0.0/8}' --set 'main.breakGlass.sealedSourceCidrs={bastion}'
for bad in 10.40.0.0/33 300.0.0.0/8 2001:db8::/129; do
  refused "a sealed source range entry out of bounds ($bad)" "sealedSourceCidrs" \
    --set 'global.trustedProxyCidrs={10.0.0.0/8}' --set "main.breakGlass.sealedSourceCidrs={$bad}"
done
# The authentication document's own list is enough: Main merges it.
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" \
  --set 'main.breakGlass.sealedSourceCidrs={10.40.0.0/24}' > /dev/null \
  || { echo "FAIL: a sealed source range with the document's trusted_proxy_cidrs was refused" >&2; exit 1; }
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" \
  --set 'global.trustedProxyCidrs={10.0.0.0/8}' \
  --set 'main.breakGlass.sealedSourceCidrs={10.40.0.0/24,2001:db8::/48}' > "$work/sealed-range.yaml"
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" \
  --set-string main.env.ELITEA_TRUSTED_PROXY_CIDRS=10.0.0.0/8 \
  --set 'main.breakGlass.sealedSourceCidrs={10.40.0.0/24}' > "$work/sealed-range-env.yaml"
helm template --api-versions cert-manager.io/v1 bg "$CHART" "${standalone[@]}" --set worker.enabled=true > "$work/sealed-off.yaml"

cat > "$work/sealed.py" <<'PY'
import sys, yaml

NAME = 'ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS'

def holders(path):
    """Every place of the render that names the variable: kind/name[/container]."""
    found = []
    for doc in yaml.safe_load_all(open(path)):
        if not doc:
            continue
        where = f"{doc.get('kind')}/{(doc.get('metadata') or {}).get('name')}"
        if doc.get('kind') == 'ConfigMap' and NAME in (doc.get('data') or {}):
            found.append((where, None))
        spec = (doc.get('spec') or {})
        template = spec.get('template') or (spec.get('jobTemplate') or {}).get('spec', {}).get('template')
        if not template:
            continue
        pod = template.get('spec') or {}
        for container in (pod.get('initContainers') or []) + (pod.get('containers') or []):
            for entry in container.get('env') or []:
                if entry.get('name') == NAME:
                    found.append((f"{where}/{container.get('name')}", entry))
    return found

failures = []
on, env_on, off = holders(sys.argv[1]), holders(sys.argv[2]), holders(sys.argv[3])
for label, got, want in (('global.trustedProxyCidrs', on, '10.40.0.0/24,2001:db8::/48'),
                         ('main.env.ELITEA_TRUSTED_PROXY_CIDRS', env_on, '10.40.0.0/24')):
    # The upgrade Job runs the self-check on the pod of the Main Deployment, so it carries the
    # same value (render-upgrade-parity.sh keeps the two equal); it is not a second source.
    mirror = [h for h in got if h[0].startswith('Job/') and h[0].split('/')[1].endswith('-upgrade')]
    got = [h for h in got if h not in mirror]
    for where, entry in mirror:
        if (entry or {}).get('value') != want:
            failures.append(f'with {label}: the upgrade Job has {entry} on {where}, want {want!r}')
    if len(got) != 1:
        failures.append(f'with {label}: want the variable in exactly one place, got {[w for w, _ in got]}')
        continue
    where, entry = got[0]
    kind, workload, container = where.split('/')
    if not (kind == 'Deployment' and workload.endswith('main') and container.endswith('main')):
        failures.append(f'with {label}: the variable is on {where}, not on the Main container of the Main Deployment')
    if (entry or {}).get('value') != want:
        failures.append(f'with {label}: the variable is {entry}, want {want!r}')
if off:
    failures.append(f'with no range the chart still sets {NAME} on {[w for w, _ in off]}')
if failures:
    print('\n'.join('FAIL: ' + f for f in failures), file=sys.stderr)
    sys.exit(1)
print('ok: the sealed source range is rendered on the Main container only, and not at all when empty')
PY
python3 "$work/sealed.py" "$work/sealed-range.yaml" "$work/sealed-range-env.yaml" "$work/sealed-off.yaml"
