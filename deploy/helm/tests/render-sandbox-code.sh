#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../.."
chart=deploy/helm/elitea
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
base=(-f "$chart/values-standalone.yaml" -f deploy/helm/tests/fixtures/network-peers.yaml --namespace platform
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)

deno_img="registry.example/elitea-code-runner@sha256:$(printf 'a%.0s' {1..64})"
rust_img="registry.example/elitea-code-runner-rust@sha256:$(printf 'b%.0s' {1..64})"
sup_img="registry.example/elitea-sandbox-supervisor@sha256:$(printf 'c%.0s' {1..64})"
init_img="registry.example/staging-init@sha256:$(printf 'd%.0s' {1..64})"

# Test 1: GKE Autopilot full 4-language + 4-preparation (7 profiles) + cert-manager + worker runtimes.
cat > "$work/autopilot.yaml" <<YAML
main:
  runtime:
    sandboxAudiences:
      - dns:elitea-sandbox-deno
      - dns:elitea-sandbox-deno-native
      - dns:elitea-sandbox-rust
      - dns:elitea-sandbox-preparation
      - dns:elitea-sandbox-javascript-preparation
      - dns:elitea-sandbox-typescript-preparation
      - dns:elitea-sandbox-rust-preparation
worker:
  enabled: true
  implementation: rust
  runtime:
    sandboxRuntimes:
      - language: python
        target: elitea-sandbox-deno:9446
        audience: dns:elitea-sandbox-deno
        image_digest: sha256:$(printf 'a%.0s' {1..64})
        policy_revision: python-js-v1
        timeout_seconds: 60
        preparation:
          target: elitea-sandbox-preparation:9448
          audience: dns:elitea-sandbox-preparation
          image_digest: sha256:$(printf 'a%.0s' {1..64})
          policy_revision: python-preparation-v1
          timeout_seconds: 120
      - language: javascript
        target: elitea-sandbox-deno-native:9452
        audience: dns:elitea-sandbox-deno-native
        image_digest: sha256:$(printf 'a%.0s' {1..64})
        policy_revision: deno-native-v2
        timeout_seconds: 60
        preparation:
          native_platform: {os: linux, arch: amd64, abi: gnu}
          target: elitea-sandbox-javascript-preparation:9449
          audience: dns:elitea-sandbox-javascript-preparation
          image_digest: sha256:$(printf 'a%.0s' {1..64})
          policy_revision: javascript-preparation-v1
          timeout_seconds: 120
      - language: typescript
        target: elitea-sandbox-deno-native:9452
        audience: dns:elitea-sandbox-deno-native
        image_digest: sha256:$(printf 'a%.0s' {1..64})
        policy_revision: deno-native-v2
        timeout_seconds: 60
        preparation:
          native_platform: {os: linux, arch: amd64, abi: gnu}
          target: elitea-sandbox-typescript-preparation:9450
          audience: dns:elitea-sandbox-typescript-preparation
          image_digest: sha256:$(printf 'a%.0s' {1..64})
          policy_revision: typescript-preparation-v1
          timeout_seconds: 120
      - language: rust
        target: elitea-sandbox-rust:9447
        audience: dns:elitea-sandbox-rust
        image_digest: sha256:$(printf 'b%.0s' {1..64})
        policy_revision: rust-v1
        timeout_seconds: 120
        preparation:
          native_platform: {os: linux, arch: amd64, abi: gnu}
          target: elitea-sandbox-rust-preparation:9451
          audience: dns:elitea-sandbox-rust-preparation
          image_digest: sha256:$(printf 'b%.0s' {1..64})
          policy_revision: rust-preparation-v1
          timeout_seconds: 300
sandboxKubernetes:
  enabled: true
  executionNamespace: elitea-code-execution
  runtimeClass:
    name: gvisor
  preparation:
    enabled: true
    namespace: elitea-code-preparation
    registryMode: public
    resolverCidrs: [203.0.113.0/24]
  supervisor:
    enabled: true
    image: ${sup_img}
    materialSecret: elitea-sandbox-material
    profiles: []
  code:
    enabled: true
    cluster: demo-gke
    imagePullPolicy: IfNotPresent
    startupTimeoutSeconds: 180
    nodeSelector: {}
    databaseSslMode: verify-ca
    codeOwnerRequester: spiffe://elitea.example/ns/platform/sa/elitea-main
    contentStagingInitImage: ${init_img}
    certManager:
      enabled: true
    deno:
      enabled: true
      image: ${deno_img}
    denoNative:
      enabled: true
    rust:
      enabled: true
      image: ${rust_img}
    preparation:
      python: {enabled: true}
      javascript: {enabled: true}
      typescript: {enabled: true}
      rust: {enabled: true}
YAML

helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/autopilot.yaml" > "$work/autopilot-out.yaml"
python3 - "$work/autopilot-out.yaml" <<'PY'
import json, sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
cm = next(d for d in docs if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-sandbox-code-profiles')
expected_files = [
    'code-deno.json',
    'code-deno-native.json',
    'code-rust.json',
    'code-python-preparation.json',
    'code-javascript-preparation.json',
    'code-typescript-preparation.json',
    'code-rust-preparation.json',
]
exec_files = {'code-deno.json', 'code-deno-native.json', 'code-rust.json'}
assert sorted(cm['data'].keys()) == sorted(expected_files), cm['data'].keys()
for name in expected_files:
    profile = json.loads(cm['data'][name])
    assert profile['database_ssl_mode'] == 'verify-ca'
    assert profile['backend']['image_pull_policy'] == 'IfNotPresent'
    assert profile['backend']['startup_timeout_seconds'] == 180
    assert 'node_selector' not in profile['backend']
    # Autopilot opts in to an empty selector and the larger harvester limits.
    assert profile['backend']['allow_empty_node_selector'] is True
    assert profile['backend']['expanded_harvester_resources'] is True
    assert profile['ca_path'] == '/run/elitea-sandbox/code-runtime-ca.pem'
    assert 'dependency_content' in profile
    assert profile['dependency_content']['ca_path'] == '/run/elitea-sandbox/code-runtime-ca.pem'
    if name in exec_files:
        assert profile['code_owner_requester'] == 'spiffe://elitea.example/ns/platform/sa/elitea-main'
    else:
        assert 'code_owner_requester' not in profile
deno_profile = json.loads(cm['data']['code-deno.json'])
assert deno_profile['languages'] == ['python']
assert deno_profile['policy_revision'] == 'python-js-v1'
assert 'native_platform' not in deno_profile
deno_native = json.loads(cm['data']['code-deno-native.json'])
assert deno_native['languages'] == ['javascript', 'typescript']
assert deno_native['native_platform'] == {'os': 'linux', 'arch': 'amd64', 'abi': 'gnu'}
assert deno_native['native_workspace_bytes'] == 536870912
py_prep = json.loads(cm['data']['code-python-preparation.json'])
assert py_prep['purpose'] == 'preparation' and py_prep['languages'] == ['python']
assert py_prep['policy_revision'] == 'python-preparation-v1'
assert 'native_platform' not in py_prep
rust_profile = json.loads(cm['data']['code-rust.json'])
assert rust_profile['native_platform'] == {'os': 'linux', 'arch': 'amd64', 'abi': 'gnu'}
assert rust_profile['native_workspace_bytes'] == 536870912

sup = next(d for d in docs if d['kind'] == 'Deployment' and d['metadata']['name'] == 'elitea-sandbox-supervisor')
assert sup['spec']['template']['metadata']['annotations']['checksum/code-profiles']
pod = sup['spec']['template']['spec']
runtime = pod['containers'][0]
assert runtime['args'] == [x for f in expected_files for x in ('--config', f'/run/elitea-sandbox/{f}')]
content_mounts = [m for m in runtime['volumeMounts'] if m['name'].startswith('content-code-')]
assert len(content_mounts) == 7, content_mounts

svcs = {d['metadata']['name'] for d in docs if d['kind'] == 'Service' and d['metadata']['name'].startswith('elitea-sandbox-')}
for expected in [
    'elitea-sandbox-supervisor',
    'elitea-sandbox-deno',
    'elitea-sandbox-deno-native',
    'elitea-sandbox-rust',
    'elitea-sandbox-preparation',
    'elitea-sandbox-javascript-preparation',
    'elitea-sandbox-typescript-preparation',
    'elitea-sandbox-rust-preparation',
]:
    assert expected in svcs, (expected, svcs)

certs = [d for d in docs if d['kind'] == 'Certificate' and d['metadata']['name'].startswith('elitea-sandbox-code-')]
assert len(certs) == 14, len(certs)
assert sum(1 for c in certs if c['spec']['usages'] == ['server auth']) == 7
assert sum(1 for c in certs if c['spec']['usages'] == ['client auth']) == 7
assert all(c['metadata']['annotations']['argocd.argoproj.io/sync-wave'] == '-5' for c in certs)

main_cm = next(d for d in docs if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-main-config')
assert main_cm['data']['ELITEA_CODE_SANDBOX_LANGUAGES'] == 'python,javascript,typescript,rust'

sup_np = next(d for d in docs if d['kind'] == 'NetworkPolicy' and d['metadata']['name'] == 'elitea-sandbox-supervisor-netpol')
sup_ports = sorted(p['port'] for p in sup_np['spec']['ingress'][0]['ports'])
assert sup_ports == [9446, 9447, 9448, 9449, 9450, 9451, 9452], sup_ports
wrk_np = next(d for d in docs if d['kind'] == 'NetworkPolicy' and d['metadata']['name'] == 'elitea-worker-netpol')
wrk_sup_ports = sorted(
    p['port']
    for rule in wrk_np['spec']['egress']
    if any(t.get('podSelector', {}).get('matchLabels', {}).get('app.kubernetes.io/component') == 'sandbox-supervisor' for t in rule.get('to', []))
    for p in rule.get('ports', [])
)
assert wrk_sup_ports == [9446, 9447, 9448, 9449, 9450, 9451, 9452], wrk_sup_ports
PY

# Test 2: Static node pool / AKS / EKS / GKE Standard shape with mirror mode.
cat > "$work/static.yaml" <<YAML
main:
  runtime:
    sandboxAudiences:
      - dns:elitea-sandbox-deno
      - dns:elitea-sandbox-preparation
sandboxKubernetes:
  enabled: true
  executionNamespace: elitea-code-execution
  runtimeClass:
    name: kata-vm-isolation
  preparation:
    enabled: true
    namespace: elitea-code-preparation
    registryMode: mirror
    mirrorCidrs: [10.42.0.10/32]
  supervisor:
    enabled: true
    image: ${sup_img}
    materialSecret: elitea-sandbox-material
    profiles: []
  code:
    enabled: true
    cluster: aks-prod
    imagePullPolicy: Never
    imagePullSecrets: [acr-pull]
    startupTimeoutSeconds: 90
    nodeSelector:
      elitea.ai/sandbox: "true"
    tolerations:
      - key: elitea.ai/sandbox
        operator: Equal
        value: "true"
        effect: NoSchedule
    databaseSslMode: verify-full
    contentStagingInitImage: ${init_img}
    deno:
      enabled: true
      image: ${deno_img}
    preparation:
      python: {enabled: true}
YAML

helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/static.yaml" > "$work/static-out.yaml"
python3 - "$work/static-out.yaml" <<'PY'
import json, sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
cm = next(d for d in docs if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-sandbox-code-profiles')
deno = json.loads(cm['data']['code-deno.json'])
assert deno['database_ssl_mode'] == 'verify-full'
assert deno['backend']['image_pull_policy'] == 'Never'
assert deno['backend']['image_pull_secrets'] == ['acr-pull']
assert deno['backend']['node_selector'] == {'elitea.ai/sandbox': 'true'}
assert deno['backend']['tolerations'] == [{'key': 'elitea.ai/sandbox', 'operator': 'Equal', 'value': 'true', 'effect': 'NoSchedule'}]
assert deno['backend']['startup_timeout_seconds'] == 90
# A pool with a selector keeps the strict worker check (no opt-in emitted).
assert 'allow_empty_node_selector' not in deno['backend']
assert deno['backend']['expanded_harvester_resources'] is True
assert not any(d['kind'] == 'Certificate' and d['metadata']['name'].startswith('elitea-sandbox-code-') for d in docs)
prep_np = next(d for d in docs if d['kind'] == 'NetworkPolicy' and d['metadata']['name'] == 'elitea-python-preparation-network')
assert prep_np['spec']['egress'][1]['to'] == [{'ipBlock': {'cidr': '10.42.0.10/32'}}]
PY

# Test 3: elitea-main Deployment carries checksum/config that tracks main.env and main.runtime changes.
helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" --show-only templates/main/deployment.yaml > "$work/main-a.yaml"
helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" --set-string main.env.ELITEA_CODE_SANDBOX_LANGUAGES=python --show-only templates/main/deployment.yaml > "$work/main-b.yaml"
helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" --set-string 'main.runtime.sandboxAudiences[0]=dns:elitea-sandbox-deno' --show-only templates/main/deployment.yaml > "$work/main-c.yaml"
python3 - "$work/main-a.yaml" "$work/main-b.yaml" "$work/main-c.yaml" <<'PY'
import sys, yaml
def checksum(path):
    doc = yaml.safe_load(open(path))
    return doc['spec']['template']['metadata']['annotations']['checksum/config']
a, b, c = map(checksum, sys.argv[1:])
assert a and b and c and a != b and a != c and b != c, (a, b, c)
PY

# Test 4: Zero-new-secret Autopilot shape (reuseWorkerMaterial + databaseSslMode=require + externalSecrets).
cat > "$work/autopilot-reuse.yaml" <<YAML
externalSecrets:
  enabled: true
  secretStoreRef:
    name: gcp-secret-store
    kind: ClusterSecretStore
  remoteKey: test-demo
  sharedProperties: true
sandboxKubernetes:
  supervisor:
    materialSecret: ""
  code:
    databaseSslMode: require
    reuseWorkerMaterial: true
YAML

helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/autopilot.yaml" -f "$work/autopilot-reuse.yaml" > "$work/reuse-out.yaml"
python3 - "$work/reuse-out.yaml" <<'PY'
import json, sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
cm = next(d for d in docs if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-sandbox-code-profiles')
for name, raw in cm['data'].items():
    profile = json.loads(raw)
    assert profile['database_ssl_mode'] == 'require', (name, profile)
    assert 'database_ca_path' not in profile, (name, profile)
    assert profile['backend']['allow_empty_node_selector'] is True, (name, profile)
    assert profile['backend']['expanded_harvester_resources'] is True, (name, profile)
    assert profile['verification_keyring_path'] == '/run/elitea-sandbox/code-command-signing-keyring.json', (name, profile)
    assert profile['database_url_path'] == '/run/elitea-sandbox/code-database-url', (name, profile)

sup = next(d for d in docs if d['kind'] == 'Deployment' and d['metadata']['name'] == 'elitea-sandbox-supervisor')
vol = next(v for v in sup['spec']['template']['spec']['volumes'] if v['name'] == 'projected-material')
secret_sources = [s['secret'] for s in vol['projected']['sources'] if 'secret' in s]
worker_sources = [s for s in secret_sources if s['name'] == 'elitea-worker-material']
assert len(worker_sources) == 1, secret_sources
assert worker_sources[0]['items'] == [
    {'key': 'command-signing-keyring.json', 'path': 'code-command-signing-keyring.json'},
    {'key': 'agent-checkpoint-connection', 'path': 'code-database-url'},
], worker_sources[0]
assert not any(s['name'] == 'elitea-sandbox-material' for s in secret_sources), secret_sources
assert not any(
    d['kind'] == 'ExternalSecret' and d['metadata']['name'] == 'elitea-sandbox-material'
    for d in docs
)
PY

# Test 4b: Opt-in native CPython runtime emits python-native-v1 / python-native-preparation-v1.
helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/autopilot.yaml" --set sandboxKubernetes.code.pythonRuntime=cpython > "$work/cpython-out.yaml"
python3 - "$work/cpython-out.yaml" <<'PY'
import json, sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
cm = next(d for d in docs if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-sandbox-code-profiles')
deno = json.loads(cm['data']['code-deno.json'])
py_prep = json.loads(cm['data']['code-python-preparation.json'])
assert deno['policy_revision'] == 'python-native-v1', deno['policy_revision']
assert py_prep['policy_revision'] == 'python-native-preparation-v1', py_prep['policy_revision']
assert deno['languages'] == ['python']
assert py_prep['languages'] == ['python']
PY

# Test 4c: with cpython the Worker's Python entry and its preparation entry send the
# revisions the supervisor was rendered with; the default render leaves them as written.
helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/autopilot.yaml" > "$work/out-default.yaml"
python3 - "$work/cpython-out.yaml" "$work/out-default.yaml" <<'PY'
import json, sys, yaml
def runtime(path):
    docs = [d for d in yaml.safe_load_all(open(path)) if d]
    for d in docs:
        if d['kind'] == 'ConfigMap':
            for key, value in d.get('data', {}).items():
                if 'sandbox_runtimes' in value:
                    return json.loads(value)['sandbox_runtimes']
    raise SystemExit('no worker runtime config in ' + path)
py = next(e for e in runtime(sys.argv[1]) if e['language'] == 'python')
assert py['policy_revision'] == 'python-native-v1', py['policy_revision']
assert py['preparation']['policy_revision'] == 'python-native-preparation-v1', py['preparation']
assert py['preparation']['target'] == 'elitea-sandbox-preparation:9448'
js = next(e for e in runtime(sys.argv[1]) if e['language'] == 'javascript')
assert js['policy_revision'] == 'deno-native-v2'
default_py = next(e for e in runtime(sys.argv[2]) if e['language'] == 'python')
assert default_py['policy_revision'] == 'python-js-v1'
assert default_py['preparation']['policy_revision'] == 'python-preparation-v1'
default_js = next(e for e in runtime(sys.argv[2]) if e['language'] == 'javascript')
assert default_js['policy_revision'] == 'deno-native-v2'
assert default_js['preparation']['policy_revision'] == 'javascript-preparation-v1'
default_ts = next(e for e in runtime(sys.argv[2]) if e['language'] == 'typescript')
assert default_ts['policy_revision'] == 'deno-native-v2'
assert default_ts['preparation']['policy_revision'] == 'typescript-preparation-v1'
PY

# Test 4d: Opt-in native Node.js 26 runtime emits node-native-v1 / node-preparation-v1
# in both supervisor profiles and Worker runtime.json without affecting Python or Rust.
helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/autopilot.yaml" --set sandboxKubernetes.code.jsRuntime=node > "$work/node-out.yaml"
python3 - "$work/node-out.yaml" "$work/out-default.yaml" <<'PY'
import json, sys, yaml
def docs(path):
    return [d for d in yaml.safe_load_all(open(path)) if d]
def runtime(items):
    for d in items:
        if d['kind'] == 'ConfigMap':
            for value in d.get('data', {}).values():
                if 'sandbox_runtimes' in value:
                    return json.loads(value)['sandbox_runtimes']
    raise SystemExit('no worker runtime config')
node_docs = docs(sys.argv[1])
cm = next(d for d in node_docs if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-sandbox-code-profiles')
assert json.loads(cm['data']['code-deno-native.json'])['policy_revision'] == 'node-native-v1'
assert json.loads(cm['data']['code-javascript-preparation.json'])['policy_revision'] == 'node-preparation-v1'
assert json.loads(cm['data']['code-typescript-preparation.json'])['policy_revision'] == 'node-preparation-v1'
assert json.loads(cm['data']['code-deno.json'])['policy_revision'] == 'python-js-v1'
assert json.loads(cm['data']['code-python-preparation.json'])['policy_revision'] == 'python-preparation-v1'
assert json.loads(cm['data']['code-rust.json'])['policy_revision'] == 'rust-v1'
rt = runtime(node_docs)
for lang in ('javascript', 'typescript'):
    entry = next(e for e in rt if e['language'] == lang)
    assert entry['policy_revision'] == 'node-native-v1', entry
    assert entry['preparation']['policy_revision'] == 'node-preparation-v1', entry
py = next(e for e in rt if e['language'] == 'python')
assert py['policy_revision'] == 'python-js-v1'
assert py['preparation']['policy_revision'] == 'python-preparation-v1'
rs = next(e for e in rt if e['language'] == 'rust')
assert rs['policy_revision'] == 'rust-v1'
default_cm = next(d for d in docs(sys.argv[2]) if d['kind'] == 'ConfigMap' and d['metadata']['name'] == 'elitea-sandbox-code-profiles')
assert json.loads(default_cm['data']['code-deno-native.json'])['policy_revision'] == 'deno-native-v2'
assert json.loads(default_cm['data']['code-javascript-preparation.json'])['policy_revision'] == 'javascript-preparation-v1'
assert json.loads(default_cm['data']['code-typescript-preparation.json'])['policy_revision'] == 'typescript-preparation-v1'
PY

# Test 5: Fail-closed refusals.
for bad in \
  '--set-json main.runtime.sandboxAudiences=[]' \
  '--set sandboxKubernetes.code.pythonRuntime=pypy' \
  '--set sandboxKubernetes.code.pythonRuntime=cpython --set-json worker.runtime.sandboxRuntimes[0].policy_revision="python-js-v2"' \
  '--set sandboxKubernetes.code.pythonRuntime=cpython --set-json worker.runtime.sandboxRuntimes[0].preparation.policy_revision="python-js-v2"' \
  '--set sandboxKubernetes.code.pythonRuntime=cpython --set sandboxKubernetes.code.deno.policyRevision=python-js-v2' \
  '--set sandboxKubernetes.code.pythonRuntime=cpython --set sandboxKubernetes.code.preparation.python.policyRevision=python-js-v2' \
  '--set sandboxKubernetes.code.jsRuntime=bun' \
  '--set sandboxKubernetes.code.jsRuntime=node --set sandboxKubernetes.code.denoNative.enabled=false' \
  '--set sandboxKubernetes.code.jsRuntime=node --set-json worker.runtime.sandboxRuntimes[1].policy_revision="deno-native-v3"' \
  '--set sandboxKubernetes.code.jsRuntime=node --set-json worker.runtime.sandboxRuntimes[1].preparation.policy_revision="js-prep-v2"' \
  '--set sandboxKubernetes.code.jsRuntime=node --set-json worker.runtime.sandboxRuntimes[2].policy_revision="deno-native-v3"' \
  '--set sandboxKubernetes.code.jsRuntime=node --set-json worker.runtime.sandboxRuntimes[2].preparation.policy_revision="ts-prep-v2"' \
  '--set sandboxKubernetes.code.jsRuntime=node --set sandboxKubernetes.code.denoNative.policyRevision=deno-native-v3' \
  '--set sandboxKubernetes.code.jsRuntime=node --set sandboxKubernetes.code.preparation.javascript.policyRevision=js-prep-v2' \
  '--set sandboxKubernetes.code.jsRuntime=node --set sandboxKubernetes.code.preparation.typescript.policyRevision=ts-prep-v2' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set sandboxKubernetes.code.denoNative.policyRevision=node-native-v1' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set sandboxKubernetes.code.preparation.javascript.policyRevision=node-preparation-v1' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set sandboxKubernetes.code.preparation.typescript.policyRevision=node-preparation-v1' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set-json worker.runtime.sandboxRuntimes[1].policy_revision="node-native-v1"' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set-json worker.runtime.sandboxRuntimes[1].preparation.policy_revision="node-preparation-v1"' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set-json worker.runtime.sandboxRuntimes[2].policy_revision="node-native-v1"' \
  '--set sandboxKubernetes.code.jsRuntime=deno --set-json worker.runtime.sandboxRuntimes[2].preparation.policy_revision="node-preparation-v1"' \
  '--set sandboxKubernetes.code.deno.image=registry.example/code:latest' \
  '--set sandboxKubernetes.code.imagePullPolicy=Always' \
  '--set sandboxKubernetes.code.databaseSslMode=disable' \
  '--set sandboxKubernetes.code.databaseSslMode=prefer' \
  '--set sandboxKubernetes.code.reuseWorkerMaterial=true' \
  '--set sandboxKubernetes.code.reuseWorkerMaterial=true --set sandboxKubernetes.code.databaseSslMode=require --set sandboxKubernetes.code.certManager.enabled=false' \
  '--set sandboxKubernetes.supervisor.materialSecret=' \
  '--set-json sandboxKubernetes.code.tolerations=[{"key":"k","operator":"Equal","value":true}]' \
  '--set-json sandboxKubernetes.code.tolerations=[{"key":"k","operator":"Maybe"}]' \
  '--set-json sandboxKubernetes.code.tolerations=[{"key":"k","operator":"Exists","value":"v"}]' \
  '--set-json sandboxKubernetes.code.tolerations=[{"operator":"Equal","value":"v"}]' \
  '--set-json sandboxKubernetes.code.tolerations=[{"key":"k","effect":"Sometimes","value":"v"}]' \
  '--set-json sandboxKubernetes.code.tolerations=[{"key":"k","value":"v","extra":"x"}]' \
  '--set sandboxKubernetes.preparation.enabled=false' \
  '--set sandboxKubernetes.code.denoNative.enabled=false' \
  '--set-json sandboxKubernetes.supervisor.profiles=[{"file":"deno.json","port":9446}]'; do
  if helm template --api-versions cert-manager.io/v1 code "$chart" "${base[@]}" -f "$work/autopilot.yaml" $bad > "$work/err" 2>&1; then
    echo "Refusal missed for: $bad" >&2
    exit 1
  fi
done
if helm template code "$chart" "${base[@]}" -f "$work/autopilot.yaml" > "$work/err" 2>&1; then
  echo "Refusal missed for missing cert-manager.io/v1 API version" >&2
  exit 1
fi

echo 'Sandbox code profile and main auto-rollout rendering checks passed'
