#!/usr/bin/env bash
# The documented staging values of the cloud executor on GKE (#3880):
# deploy/helm/elitea/values-cloud-executor-gke.yaml over values-gke.yaml, the
# same file the docs page deployment/cloud-executor-staging shows (a docs test
# keeps the two equal). Checks that it renders where the Prometheus-free GKE
# example renders, that the supervisor, the workspace profile, the egress
# proxy and the worker's side are all there and agree, that nothing
# cluster-wide or privileged appears, and that an unfilled placeholder is
# refused.
#
# Needs helm (dependencies built: deploy/helm/elitea/build-deps.sh) and
# python3 with PyYAML. No cluster, no network.
set -euo pipefail
cd "$(dirname "$0")/../../.."
chart=deploy/helm/elitea
fixtures=deploy/helm/tests/fixtures
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT

grep -q 'render-cloud-executor-gke.sh' .github/workflows/helm-lint.yml \
  || { echo "render-cloud-executor-gke: .github/workflows/helm-lint.yml does not run this script" >&2; exit 1; }

files=(-f "$chart/values-gke.yaml" -f "$fixtures/gke-operator-values.yaml" -f "$chart/values-cloud-executor-gke.yaml")
helm template --api-versions cert-manager.io/v1 ci-release "$chart" "${files[@]}" \
  -f "$fixtures/cloud-executor-gke-operator-values.yaml" > "$work/out.yaml"

# The example alone must NOT render: its <...> placeholders are the operator's.
if helm template --api-versions cert-manager.io/v1 ci-release "$chart" "${files[@]}" > "$work/placeholder.out" 2>&1; then
  echo "render-cloud-executor-gke: the example rendered with its placeholders left" >&2; exit 1
fi
grep -q 'runner-image-digest' "$work/placeholder.out" || {
  echo "render-cloud-executor-gke: the refusal does not name the runner image placeholder" >&2; cat "$work/placeholder.out" >&2; exit 1; }

python3 - "$work/out.yaml" <<'PY'
import json, sys, yaml
docs = list(filter(None, yaml.safe_load_all(open(sys.argv[1]))))
named = {(d['kind'], d['metadata']['name']): d for d in docs}
runner = 'registry.example.com/elitea-workspace-runner-factory@sha256:' + 'c' * 64

# The supervisor's workspace profile names the runner image, the RuntimeClass
# and GKE Sandbox's node label, and reaches the worker's Service.
profile = json.loads(named['ConfigMap', 'elitea-sandbox-workspace-profile']['data']['workspace.json'])
assert profile['image'] == runner, profile['image']
backend = profile['backend']
assert backend['kind'] == 'kubernetes' and backend['runtime_class'] == 'gvisor', backend
assert backend['namespace'] == 'elitea-code-execution', backend
assert profile['audience'] == 'dns:elitea-sandbox-workspace', profile
assert ('Service', 'elitea-sandbox-workspace') in named

# The worker's side and Main agree with it.
runtime = named['ConfigMap', next(n for k, n in named if k == 'ConfigMap' and n.endswith('worker-runtime'))]
assert 'elitea-sandbox-workspace:9470' in json.dumps(runtime['data']), 'the worker does not dial the profile Service'
main_env = next(d['data'] for (k, n), d in named.items() if k == 'ConfigMap' and d['data'].get('ELITEA_CLOUD_EXECUTOR_CONFIGURED'))
assert main_env['ELITEA_CLOUD_EXECUTOR_CONFIGURED'] == 'true', main_env['ELITEA_CLOUD_EXECUTOR_CONFIGURED']

# The supervisor runs from the chart; the egress proxy runs; direct egress for
# workspace runs does not exist (a project reaches only its allowlist, through
# the proxy), and the privileged runtime installer is not rendered.
assert any(k == 'Deployment' and n.endswith('sandbox-supervisor') for k, n in named), 'no supervisor'
assert any(k == 'Deployment' and 'egress-proxy' in n for k, n in named), 'no egress proxy'
assert ('NetworkPolicy', 'elitea-workspace-run-egress') not in named, 'direct egress rendered'
assert not any(d['kind'] == 'RuntimeClass' for d in docs), 'the chart created a RuntimeClass'
assert not any(d['kind'] == 'DaemonSet' and 'runtime' in d['metadata']['name'] for d in docs), 'the installer rendered'

# The supervisor may read only the one RuntimeClass.
role = named['ClusterRole', next(n for k, n in named if k == 'ClusterRole' and 'runtimeclass' in n)]
assert role['rules'][0]['resourceNames'] == ['gvisor'], role['rules']

# External Secrets lists the three Secrets the docs create.
externals = {n for k, n in named if k == 'ExternalSecret'}
for secret in ('elitea-sandbox-material', 'elitea-egress-token-signing', 'elitea-egress-proxy-keys'):
    assert secret in externals, f'no ExternalSecret for {secret}'
PY
echo "render-cloud-executor-gke: ok"
