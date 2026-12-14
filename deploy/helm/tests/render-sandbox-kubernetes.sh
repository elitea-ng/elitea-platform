#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../.."
chart=deploy/helm/elitea
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
base=(-f "$chart/values-standalone.yaml" -f deploy/helm/tests/fixtures/network-peers.yaml --namespace platform
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" > "$work/default.yaml"
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" \
  --set sandboxKubernetes.enabled=true \
  --set sandboxKubernetes.executionNamespace=code-execution \
  --show-only templates/sandbox/kubernetes-boundary.yaml > "$work/boundary.yaml"
python3 - "$work/default.yaml" "$work/boundary.yaml" <<'PY'
import sys, yaml
baseline = list(filter(None, yaml.safe_load_all(open(sys.argv[1]))))
assert not any(d.get('metadata', {}).get('name') == 'elitea-code-supervisor' for d in baseline)
assert not any(d.get('metadata', {}).get('name') == 'elitea-python-preparation-network' for d in baseline)
docs = list(yaml.safe_load_all(open(sys.argv[2])))
assert len(docs) == 9
by_kind = {d['kind']: d for d in docs if d['kind'] != 'ServiceAccount'}
ns = by_kind['Namespace']
assert ns['metadata']['name'] == 'code-execution'
assert ns['metadata']['labels']['pod-security.kubernetes.io/enforce'] == 'restricted'
for kind in ['Namespace', 'NetworkPolicy', 'ResourceQuota']:
    assert by_kind[kind]['metadata']['annotations']['helm.sh/resource-policy'] == 'keep'
network = by_kind['NetworkPolicy']['spec']
assert network == dict(podSelector={}, policyTypes=['Ingress', 'Egress'], ingress=[], egress=[])
assert by_kind['ResourceQuota']['spec']['hard']['count/pods'] == '128'
accounts = {d['metadata']['name']: d for d in docs if d['kind'] == 'ServiceAccount'}
assert accounts['elitea-code']['automountServiceAccountToken'] is False
assert accounts['elitea-code']['metadata']['namespace'] == 'code-execution'
assert accounts['elitea-sandbox-supervisor']['metadata']['namespace'] == 'platform'
assert accounts['elitea-sandbox-supervisor']['automountServiceAccountToken'] is True
assert by_kind['Role']['rules'] == [
    dict(apiGroups=[''], resources=['pods'], verbs=['create', 'get', 'list', 'patch', 'delete']),
    dict(apiGroups=[''], resources=['pods/exec'], verbs=['create', 'get']),
    dict(apiGroups=[''], resources=['pods/log'], verbs=['get']),
]
assert by_kind['RoleBinding']['subjects'] == [dict(kind='ServiceAccount', name='elitea-sandbox-supervisor', namespace='platform')]
# Code Pods verify their RuntimeClass before creation (#2968), so the one
# cluster-scoped grant renders with the boundary itself: `get` on that one
# RuntimeClass, bound to the supervisor.
role = by_kind['ClusterRole']
assert role['rules'] == [dict(apiGroups=['node.k8s.io'], resources=['runtimeclasses'],
                              resourceNames=['gvisor'], verbs=['get'])]
assert by_kind['ClusterRoleBinding']['subjects'] == [
    dict(kind='ServiceAccount', name='elitea-sandbox-supervisor', namespace='platform')]
for doc in docs:
    if doc['kind'] not in ['Namespace', 'ServiceAccount', 'ClusterRole', 'ClusterRoleBinding']:
        assert doc['metadata']['namespace'] == 'code-execution'
PY
for namespace in platform default kube-system ''; do
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" --set sandboxKubernetes.enabled=true \
      --set "sandboxKubernetes.executionNamespace=$namespace" > "$work/invalid" 2>&1; then
    echo "Unsafe namespace accepted: $namespace" >&2; exit 1
  fi
  grep -Fq 'sandboxKubernetes.executionNamespace' "$work/invalid"
done
for count in 0 4097 1.5; do
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" --set sandboxKubernetes.enabled=true \
      --set sandboxKubernetes.executionNamespace=code-execution \
      --set "sandboxKubernetes.maxPods=$count" > "$work/invalid" 2>&1; then
    echo "Invalid capacity accepted: $count" >&2; exit 1
  fi
  grep -Fq 'sandboxKubernetes.maxPods' "$work/invalid"
done
supervisor=(--set sandboxKubernetes.enabled=true
  --set sandboxKubernetes.executionNamespace=code-execution
  --set sandboxKubernetes.supervisor.enabled=true
  --set sandboxKubernetes.supervisor.materialSecret=sandbox-material
  --set sandboxKubernetes.supervisor.profiles[0].file=deno.json
  --set sandboxKubernetes.supervisor.profiles[0].port=9446
  --set sandboxKubernetes.supervisor.profiles[1].file=rust.json
  --set sandboxKubernetes.supervisor.profiles[1].port=9447
  --set sandboxKubernetes.supervisor.image=registry/supervisor@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa)
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" \
  --show-only templates/sandbox/supervisor.yaml > "$work/supervisor.yaml"
python3 - "$work/supervisor.yaml" <<'PYTEST'
import sys, yaml
docs = {d['kind']:d for d in yaml.safe_load_all(open(sys.argv[1]))}
deployment, service = docs['Deployment'], docs['Service']
assert deployment['spec']['replicas'] == 1
pod = deployment['spec']['template']['spec']
assert pod['serviceAccountName'] == 'elitea-sandbox-supervisor'
assert pod['securityContext']['runAsUser'] == 10001
assert len(pod['containers']) == 1
init, runtime = pod['initContainers'][0], pod['containers'][0]
assert init['image'] == runtime['image']
assert init['args'] == ['--prepare-material','/run/projected-material','/run/elitea-sandbox']
# ADR-0058 E3.8 (#2380): a failed material check names its fault code in
# the termination message.
assert init['terminationMessagePolicy'] == 'FallbackToLogsOnError'
assert runtime['args'] == ['--config','/run/elitea-sandbox/deno.json','--config','/run/elitea-sandbox/rust.json']
assert runtime['volumeMounts'] == [{'name':'private-material','mountPath':'/run/elitea-sandbox','readOnly':True},{'name':'tmp','mountPath':'/tmp'}]
for container in [init, runtime]:
    assert container['securityContext']['allowPrivilegeEscalation'] is False
    assert container['securityContext']['readOnlyRootFilesystem'] is True
    assert container['securityContext']['capabilities']['drop'] == ['ALL']
assert not any('hostPath' in v for v in pod['volumes'])
# ADR-0058 E3.8 (#2380): the signal report is off by default (it needs
# cert-manager), so the material is the plain Secret and no report variable
# is set; the on case is pinned below.
assert pod['volumes'][0]['secret']['defaultMode'] == 0o440
assert not any(e['name'].startswith('ELITEA_SANDBOX_SIGNAL_REPORT_') for e in runtime.get('env', []))
assert pod['volumes'][1]['emptyDir']['medium'] == 'Memory'
assert pod['volumes'][2]['emptyDir']['sizeLimit'] == '256Mi'
assert service['spec']['type'] == 'ClusterIP'
assert [p['port'] for p in service['spec']['ports']] == [9446,9447]
PYTEST
for invalid in 'sandboxKubernetes.supervisor.image=runtime:latest' \
    'sandboxKubernetes.supervisor.profiles[1].port=9446' \
    'sandboxKubernetes.supervisor.profiles[0].file=../escape' \
    'sandboxKubernetes.enabled=false'; do
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" --set "$invalid" > "$work/invalid" 2>&1; then
    echo "Unsafe supervisor configuration accepted: $invalid" >&2; exit 1
  fi
  grep -Fq 'Kubernetes' "$work/invalid"
done
cat > "$work/preparation-values.yaml" <<'YAML'
sandboxKubernetes:
  enabled: true
  executionNamespace: code-execution
  preparation:
    enabled: true
    namespace: python-preparation
    resolverCidrs: [203.0.113.0/24, "2001:db8::/64"]
  supervisor:
    enabled: true
    image: registry/supervisor@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    materialSecret: sandbox-material
    profiles:
      - file: deno.json
        port: 9446
        serviceName: elitea-sandbox-deno
      - file: rust.json
        port: 9447
        serviceName: elitea-sandbox-rust
      - file: preparation.json
        port: 9448
        serviceName: elitea-sandbox-preparation
    contentStaging:
      - {name: deno, sizeMiB: 256}
      - {name: preparation, sizeMiB: 256}
    contentStagingInitImage: registry/staging-init@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
    resources:
      limits: {cpu: "1", memory: 1Gi}
sandboxImageWarmup:
  enabled: true
  nodeSelector: {elitea.ai/sandbox: "true"}
  images:
    - name: deno
      image: registry/deno@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
    - name: preparation
      image: registry/preparation@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
YAML
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/preparation-values.yaml" \
  --show-only templates/sandbox/kubernetes-boundary.yaml \
  --show-only templates/sandbox/preparation-boundary.yaml \
  --show-only templates/sandbox/supervisor.yaml \
  --show-only templates/sandbox/image-warmup.yaml > "$work/preparation.yaml"
python3 - "$work/preparation.yaml" <<'PYTEST'
import sys, yaml
from collections import Counter
docs = list(filter(None, yaml.safe_load_all(open(sys.argv[1]))))
execution = {d['kind']: d for d in docs if d.get('metadata', {}).get('namespace') == 'code-execution'}
assert execution['NetworkPolicy']['spec'] == dict(podSelector={}, policyTypes=['Ingress','Egress'], ingress=[], egress=[])
preparation = {d['kind']: d for d in docs if d.get('metadata', {}).get('namespace') == 'python-preparation'}
namespace = next(d for d in docs if d['kind']=='Namespace' and d['metadata']['name']=='python-preparation')
assert namespace['metadata']['labels']['pod-security.kubernetes.io/enforce'] == 'restricted'
for doc in [namespace, preparation['NetworkPolicy'], preparation['ResourceQuota']]:
    assert doc['metadata']['annotations']['helm.sh/resource-policy'] == 'keep'
network = preparation['NetworkPolicy']['spec']
assert network['podSelector'] == {}
assert network['policyTypes'] == ['Ingress','Egress']
assert network['ingress'] == []
assert network['egress'] == [
    dict(to=[dict(namespaceSelector=dict(matchLabels={'kubernetes.io/metadata.name':'kube-system'}),
                  podSelector=dict(matchLabels={'k8s-app':'kube-dns'}))],
         ports=[dict(protocol='UDP',port=53),dict(protocol='TCP',port=53)]),
    dict(to=[dict(ipBlock=dict(cidr='203.0.113.0/24')),dict(ipBlock=dict(cidr='2001:db8::/64'))],
         ports=[dict(protocol='TCP',port=443)]),
]
assert preparation['ResourceQuota']['spec']['hard']['count/pods'] == '4'
assert preparation['ServiceAccount']['metadata']['name'] == 'elitea-code'
assert preparation['ServiceAccount']['automountServiceAccountToken'] is False
assert preparation['Role']['rules'] == execution['Role']['rules']
assert preparation['RoleBinding']['subjects'] == [dict(kind='ServiceAccount',name='elitea-sandbox-supervisor',namespace='platform')]
assert Counter(d['kind'] for d in docs)['ClusterRole'] == 1
assert Counter(d['kind'] for d in docs)['Deployment'] == 1
pod = next(d for d in docs if d['kind']=='Deployment')['spec']['template']['spec']
assert len(pod['containers']) == 1
runtime = pod['containers'][0]
assert runtime['args'] == ['--config','/run/elitea-sandbox/deno.json','--config','/run/elitea-sandbox/rust.json','--config','/run/elitea-sandbox/preparation.json']
assert runtime['resources']['limits']['memory'] == '1Gi'
assert runtime['volumeMounts'] == [
    dict(name='private-material',mountPath='/run/elitea-sandbox',readOnly=True),
    dict(name='tmp',mountPath='/tmp'),
    dict(name='content-deno',mountPath='/run/elitea-sandbox-content/deno'),
    dict(name='content-preparation',mountPath='/run/elitea-sandbox-content/preparation'),
]
material, staging = pod['initContainers']
assert material['image'] == runtime['image']
assert staging['image'] == 'registry/staging-init@sha256:'+'b'*64
assert staging['command'] == ['/bin/sh','-c']
assert staging['args'] == [
    'set -eu; umask 077; for directory; do mkdir -p "$directory"; chmod 0700 "$directory"; done',
    'prepare-content-staging','/run/elitea-sandbox-content/deno/private','/run/elitea-sandbox-content/preparation/private',
]
assert staging['volumeMounts'] == runtime['volumeMounts'][2:]
assert pod['securityContext']['runAsUser'] == 10001
for container in [material,staging,runtime]:
    assert container['securityContext']['allowPrivilegeEscalation'] is False
    assert container['securityContext']['readOnlyRootFilesystem'] is True
    assert container['securityContext']['capabilities']['drop'] == ['ALL']
assert not any('hostPath' in v for v in pod['volumes'])
assert pod['volumes'][2:] == [
    dict(name='tmp',emptyDir=dict(medium='Memory',sizeLimit='256Mi')),
    dict(name='content-deno',emptyDir=dict(medium='Memory',sizeLimit='256Mi')),
    dict(name='content-preparation',emptyDir=dict(medium='Memory',sizeLimit='256Mi')),
]
services = {d['metadata']['name']:d for d in docs if d['kind']=='Service'}
assert [p['port'] for p in services['elitea-sandbox-supervisor']['spec']['ports']] == [9446,9447,9448]
for index,name in enumerate(['elitea-sandbox-deno','elitea-sandbox-rust','elitea-sandbox-preparation']):
    service = services[name]['spec']
    assert service['type'] == 'ClusterIP'
    assert service['selector'] == services['elitea-sandbox-supervisor']['spec']['selector']
    assert service['ports'] == [dict(name=f'profile-{index}',port=9446+index,targetPort=f'profile-{index}')]
warmer = next(d for d in docs if d['kind']=='DaemonSet')['spec']['template']['spec']
assert warmer['automountServiceAccountToken'] is False
assert warmer['nodeSelector'] == {'elitea.ai/sandbox':'true'}
assert [c['name'] for c in warmer['containers']] == ['deno','preparation']
assert all('@sha256:' in c['image'] for c in warmer['containers'])
PYTEST
for invalid in 'sandboxKubernetes.preparation.namespace=platform' \
    'sandboxKubernetes.preparation.namespace=code-execution' \
    'sandboxKubernetes.preparation.namespace=default' \
    'sandboxKubernetes.preparation.namespace=kube-system' \
    'sandboxKubernetes.preparation.namespace=' \
    'sandboxKubernetes.preparation.maxPods=0' \
    'sandboxKubernetes.preparation.maxPods=4097' \
    'sandboxKubernetes.preparation.maxPods=1.5' \
    'sandboxKubernetes.supervisor.enabled=false' \
    'sandboxKubernetes.enabled=false' \
    'sandboxKubernetes.preparation.resolverCidrs[0]=0.0.0.0/0' \
    'sandboxKubernetes.preparation.resolverCidrs[0]=::/0' \
    'sandboxKubernetes.preparation.resolverCidrs[0]=registry.example' \
    'sandboxKubernetes.preparation.resolverCidrs[0]=203.0.113.0/33' \
    'sandboxKubernetes.preparation.resolverCidrs[1]=203.0.113.0/24' \
    'sandboxKubernetes.supervisor.contentStaging[0].name=../escape' \
    'sandboxKubernetes.supervisor.contentStaging[1].name=deno' \
    'sandboxKubernetes.supervisor.contentStaging[0].sizeMiB=0' \
    'sandboxKubernetes.supervisor.contentStaging[0].sizeMiB=1025' \
    'sandboxKubernetes.supervisor.contentStaging[0].sizeMiB=1.5' \
    'sandboxKubernetes.supervisor.contentStagingInitImage=init:latest' \
    'sandboxKubernetes.supervisor.contentStagingInitImage=' \
    'sandboxKubernetes.supervisor.profiles[2].serviceName=elitea-sandbox-deno' \
    'sandboxKubernetes.supervisor.profiles[2].serviceName=elitea-sandbox-supervisor' \
    'sandboxKubernetes.supervisor.profiles[2].serviceName=elitea-main' \
    'sandboxKubernetes.supervisor.profiles[2].serviceName=../escape'; do
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/preparation-values.yaml" \
      --set "$invalid" > "$work/invalid" 2>&1; then
    echo "Unsafe preparation configuration accepted: $invalid" >&2; exit 1
  fi
  grep -Eq 'Kubernetes|sandboxKubernetes' "$work/invalid"
done
for invalid in 'sandboxKubernetes.preparation.resolverCidrs=[]' \
    'sandboxKubernetes.preparation.dnsNamespaceLabels=null' \
    'sandboxKubernetes.preparation.dnsPodLabels=null'; do
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/preparation-values.yaml" \
      --set-json "$invalid" > "$work/invalid" 2>&1; then
    echo "Unscoped preparation configuration accepted" >&2; exit 1
  fi
  grep -Fq 'Kubernetes' "$work/invalid"
done
# #3490, #3491: in mirror mode preparation egress is the mirror CIDRs only;
# the public resolver CIDRs are refused beside them.
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/preparation-values.yaml" \
  --set-json 'sandboxKubernetes.preparation.resolverCidrs=[]' \
  --set sandboxKubernetes.preparation.registryMode=mirror \
  --set-json 'sandboxKubernetes.preparation.mirrorCidrs=["198.51.100.16/28","2001:db8:1::/64"]' \
  --show-only templates/sandbox/preparation-boundary.yaml > "$work/preparation-mirror.yaml"
python3 - "$work/preparation-mirror.yaml" <<'PYTEST'
import sys, yaml
docs = list(filter(None, yaml.safe_load_all(open(sys.argv[1]))))
network = next(d for d in docs if d['kind'] == 'NetworkPolicy')['spec']
assert network['egress'][1] == dict(
    to=[dict(ipBlock=dict(cidr='198.51.100.16/28')), dict(ipBlock=dict(cidr='2001:db8:1::/64'))],
    ports=[dict(protocol='TCP', port=443)])
assert len(network['egress']) == 2
cidrs = [b['ipBlock']['cidr'] for rule in network['egress'] for b in rule['to'] if 'ipBlock' in b]
assert '203.0.113.0/24' not in cidrs and '2001:db8::/64' not in cidrs, cidrs
# #3666: Python preparation (the pods of this namespace) reaches only the
# mirror CIDRs, besides DNS: the Pyodide and PyPI mirrors' addresses.
python = next(d for d in docs if d['kind'] == 'NetworkPolicy' and d['metadata']['name'] == 'elitea-python-preparation-network')
assert python['spec']['podSelector'] == {}, python['spec']
assert python['spec']['policyTypes'] == ['Ingress', 'Egress'] and python['spec']['ingress'] == []
web = [b for rule in python['spec']['egress'] for b in rule['to'] if 'ipBlock' in b]
assert [b['ipBlock']['cidr'] for b in web] == ['198.51.100.16/28', '2001:db8:1::/64'], web
assert all('except' not in b['ipBlock'] for b in web)
assert [r['ports'] for r in python['spec']['egress'] if any('ipBlock' in b for b in r['to'])] == [[dict(protocol='TCP', port=443)]]
PYTEST
for invalid in \
    'sandboxKubernetes.preparation.registryMode="mirror"|sandboxKubernetes.preparation.mirrorCidrs=["198.51.100.16/28"]' \
    'sandboxKubernetes.preparation.registryMode="mirror"|sandboxKubernetes.preparation.resolverCidrs=[]' \
    'sandboxKubernetes.preparation.registryMode="mirror"|sandboxKubernetes.preparation.resolverCidrs=[]|sandboxKubernetes.preparation.mirrorCidrs=["0.0.0.0/0"]' \
    'sandboxKubernetes.preparation.registryMode="mirror"|sandboxKubernetes.preparation.resolverCidrs=[]|sandboxKubernetes.preparation.mirrorCidrs=["mirror.example"]' \
    'sandboxKubernetes.preparation.mirrorCidrs=["198.51.100.16/28"]' \
    'sandboxKubernetes.preparation.registryMode="proxy"'; do
  args=()
  IFS='|' read -ra parts <<< "$invalid"
  for part in "${parts[@]}"; do args+=(--set-json "$part"); done
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/preparation-values.yaml" \
      "${args[@]}" > "$work/invalid" 2>&1; then
    echo "Unsafe preparation mirror configuration accepted: $invalid" >&2; exit 1
  fi
  grep -Eq 'Kubernetes|sandboxKubernetes' "$work/invalid"
done
python3 - "$work" <<'PYTEST'
import pathlib, sys, yaml
work = pathlib.Path(sys.argv[1])
names = ['mixed-execution', 'rust-execution', 'native-deno-execution',
         'python-preparation', 'javascript-preparation', 'typescript-preparation',
         'rust-preparation', 'extra-profile']
for count in [7, 8]:
    supervisor = dict(
        enabled=True, materialSecret='sandbox-material',
        image='registry/supervisor@sha256:'+'a'*64,
        profiles=[dict(file=f'{name}.json', port=9446+index,
                       serviceName=f'elitea-sandbox-{name}')
                  for index, name in enumerate(names[:count])],
        contentStaging=[dict(name=name, sizeMiB=1) for name in names[:count]],
        contentStagingInitImage='registry/staging-init@sha256:'+'b'*64,
    )
    values = dict(sandboxKubernetes=dict(enabled=True, executionNamespace='code-execution',
                                         supervisor=supervisor))
    (work/f'profiles-{count}.yaml').write_text(yaml.safe_dump(values))
PYTEST
for count in 7 8; do
  helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/profiles-$count.yaml" \
    --show-only templates/sandbox/supervisor.yaml > "$work/rendered-profiles-$count.yaml"
  python3 - "$work/rendered-profiles-$count.yaml" "$count" <<'PYTEST'
import sys, yaml
docs = list(yaml.safe_load_all(open(sys.argv[1])))
count = int(sys.argv[2])
pod = next(d for d in docs if d['kind']=='Deployment')['spec']['template']['spec']
runtime = pod['containers'][0]
assert len(runtime['args']) == 2*count
assert runtime['args'][::2] == ['--config']*count
assert len(set(runtime['args'][1::2])) == count
assert [p['containerPort'] for p in runtime['ports'] if p['name'].startswith('profile-')] == list(range(9446, 9446+count))
# The metrics port (ADR-0058 E8.19, on by default) is the only other port.
assert [p['name'] for p in runtime['ports'] if not p['name'].startswith('profile-')] == ['metrics']
staging = runtime['volumeMounts'][2:]
assert len(staging) == count
assert len(set(m['name'] for m in staging)) == count
assert len(set(m['mountPath'] for m in staging)) == count
assert pod['initContainers'][1]['volumeMounts'] == staging
assert pod['initContainers'][1]['args'][2:] == [m['mountPath']+'/private' for m in staging]
assert len(pod['volumes']) == 3+count
assert pod['volumes'][2] == dict(name='tmp',emptyDir=dict(medium='Memory',sizeLimit='256Mi'))
assert all(v['emptyDir']==dict(medium='Memory',sizeLimit='1Mi') for v in pod['volumes'][3:])
services = [d for d in docs if d['kind']=='Service']
assert len(services) == 1+count
assert len(set(d['metadata']['name'] for d in services)) == 1+count
assert [p['port'] for p in services[0]['spec']['ports']] == list(range(9446, 9446+count))
for index, service in enumerate(services[1:]):
    assert service['spec']['ports'] == [dict(name=f'profile-{index}',port=9446+index,targetPort=f'profile-{index}')]
PYTEST
done
for invalid in 'sandboxKubernetes.supervisor.profiles[8].file=ninth.json' \
    'sandboxKubernetes.supervisor.contentStaging[8].name=ninth' \
    'sandboxKubernetes.supervisor.profiles[7].file=mixed-execution.json' \
    'sandboxKubernetes.supervisor.profiles[7].port=9446' \
    'sandboxKubernetes.supervisor.profiles[7].serviceName=elitea-sandbox-mixed-execution' \
    'sandboxKubernetes.supervisor.contentStaging[7].name=mixed-execution'; do
  if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/profiles-8.yaml" \
      --set "$invalid" > "$work/invalid" 2>&1; then
    echo "Unsafe eight-profile configuration accepted: $invalid" >&2; exit 1
  fi
  grep -Fq 'Kubernetes' "$work/invalid"
done
if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" -f "$work/profiles-8.yaml" \
    --set-json 'sandboxKubernetes.supervisor.profiles=[]' > "$work/invalid" 2>&1; then
  echo 'Empty supervisor profile list accepted' >&2; exit 1
fi
grep -Fq 'one to eight profiles' "$work/invalid"
# A Code runtime in the execution namespace has no network. Original Code with a
# platform client relies on exactly this boundary: a failed runtime cannot have
# reached anything but Main's receipted broker. NetworkPolicies are additive, so
# the deny-all policy must render whenever the Kubernetes sandbox is enabled, and
# nothing else in that namespace may allow traffic.
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" > "$work/full-supervisor.yaml"
python3 - "$work/full-supervisor.yaml" <<'PYTEST'
import sys, yaml
docs = list(filter(None, yaml.safe_load_all(open(sys.argv[1]))))
policies = [d for d in docs if d['kind'] == 'NetworkPolicy' and d['metadata'].get('namespace') == 'code-execution']
assert [d['metadata']['name'] for d in policies] == ['elitea-code-deny-network'], policies
assert policies[0]['spec'] == dict(podSelector={}, policyTypes=['Ingress', 'Egress'], ingress=[], egress=[])
PYTEST
# ADR-0058 E3.8 (#2380): the supervisor's peer identity refusal report. With
# the supervisor and elitea-main's platform listener on, the chart renders
# the client Certificate, puts dns:elitea-sandbox-supervisor on elitea-main's
# ELITEA_SECURITY_SIGNAL_CLIENTS and admits the supervisor pods on the
# platform port. With signalReport off, or without the platform listener,
# none of it renders: no Certificate, no identity, no report variables, the
# plain material Secret.
signal_render() {
  helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" "$@" > "$work/signals.yaml"
}
signal_check() {
  python3 - "$work/signals.yaml" "$1" <<'PYTEST'
import sys, yaml
on = sys.argv[2] == 'on'
docs = list(filter(None, yaml.safe_load_all(open(sys.argv[1]))))
certs = [d for d in docs if d['kind'] == 'Certificate' and d['metadata']['name'] == 'elitea-sandbox-supervisor-signal-client']
deployment = next(d for d in docs if d['kind'] == 'Deployment' and d['metadata']['name'] == 'elitea-sandbox-supervisor')
pod = deployment['spec']['template']['spec']
env = {e['name'] for e in pod['containers'][0].get('env', [])}
report_env = {n for n in env if n.startswith('ELITEA_SANDBOX_SIGNAL_REPORT_')}
main_cm = [d for d in docs if d['kind'] == 'ConfigMap' and 'ELITEA_SECURITY_SIGNAL_CLIENTS' in (d.get('data') or {})]
clients = main_cm[0]['data']['ELITEA_SECURITY_SIGNAL_CLIENTS'].split(',') if main_cm else []
netpol = [d for d in docs if d['kind'] == 'NetworkPolicy' and d['metadata']['name'] == 'elitea-main-netpol']
peers = []
for policy in netpol:
    for rule in policy['spec'].get('ingress', []):
        if any(p['port'] == 9446 for p in rule.get('ports', [])):
            peers += [f.get('podSelector', {}).get('matchLabels', {}) for f in rule.get('from', [])]
supervisor_peer = {'app.kubernetes.io/component': 'sandbox-supervisor', 'app.kubernetes.io/instance': 'sandbox'}
if on:
    assert len(certs) == 1, certs
    spec = certs[0]['spec']
    assert spec['dnsNames'] == ['elitea-sandbox-supervisor'] and spec['usages'] == ['client auth']
    assert spec['secretName'] == 'elitea-sandbox-supervisor-signal-client-tls'
    assert spec['privateKey'] == {'algorithm': 'ECDSA', 'size': 256, 'rotationPolicy': 'Always'}
    assert len(report_env) == 5, report_env
    assert 'dns:elitea-sandbox-supervisor' in clients, clients
    assert supervisor_peer in peers, peers
    # The client certificate is one more source of the projected material,
    # so prepare-material copies it into the owner-private directory.
    projected = pod['volumes'][0]['projected']
    assert projected['defaultMode'] == 0o440
    assert projected['sources'] == [
        {'secret': {'name': 'sandbox-material'}},
        {'secret': {'name': 'elitea-sandbox-supervisor-signal-client-tls', 'items': [
            {'key': 'tls.crt', 'path': 'signal-report-client.crt'},
            {'key': 'tls.key', 'path': 'signal-report-client.key'},
            {'key': 'ca.crt', 'path': 'signal-report-ca.crt'}]}}]
    values = {e['name']: e.get('value') for e in pod['containers'][0]['env']}
    assert values['ELITEA_SANDBOX_SIGNAL_REPORT_TARGET'] == 'elitea-main:9446', values
    assert values['ELITEA_SANDBOX_SIGNAL_REPORT_SERVER_NAME'] == 'elitea-main', values
    assert values['ELITEA_SANDBOX_SIGNAL_REPORT_CA_FILE'] == '/run/elitea-sandbox/signal-report-ca.crt'
    assert values['ELITEA_SANDBOX_SIGNAL_REPORT_CERT_FILE'] == '/run/elitea-sandbox/signal-report-client.crt'
    assert values['ELITEA_SANDBOX_SIGNAL_REPORT_KEY_FILE'] == '/run/elitea-sandbox/signal-report-client.key'
else:
    assert not certs and not report_env, (certs, report_env)
    assert 'dns:elitea-sandbox-supervisor' not in clients, clients
    assert supervisor_peer not in peers, peers
    assert 'secret' in pod['volumes'][0], pod['volumes'][0]
PYTEST
}
# Off by default: it needs cert-manager, and the supervisor would wait for
# the issued Secret.
signal_render
signal_check off
signal_render --set sandboxKubernetes.supervisor.signalReport.enabled=true
signal_check on
# Turned on without the platform listener (the pre-S10 switches: runtime,
# worker and the providers off): still nothing renders.
helm template --api-versions cert-manager.io/v1 sandbox "$chart" -f deploy/helm/tests/fixtures/features-off.yaml --namespace platform \
  --set llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://elitea.invalid/llm/v1 \
  --set llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
  "${supervisor[@]}" --set sandboxKubernetes.supervisor.signalReport.enabled=true > "$work/signals.yaml"
signal_check off
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" \
  --set sandboxKubernetes.supervisor.signalReport.enabled=true \
  --set sandboxKubernetes.supervisor.signalReport.target=main.platform.svc:9446 \
  --set sandboxKubernetes.supervisor.signalReport.serverName=main.example \
  --show-only templates/sandbox/supervisor.yaml > "$work/signals-target.yaml"
grep -Fq '"main.platform.svc:9446"' "$work/signals-target.yaml"
grep -Fq '"main.example"' "$work/signals-target.yaml"
# ADR-0058 E3.8 (#2380, owner decision 2026-12-10): the supervisor's start
# alert. A failed material check leaves the pod in init, so the chart alerts
# on the prepare-material init container over kube-state-metrics instead of a
# sandbox.violation signal. It renders with the supervisor where the
# Prometheus Operator API is served, by default; not with the value off,
# without the API or without the supervisor. Then, with promtool, `promtool
# test rules` on fixtures/sandbox-material-alerts.test.yaml proves it fires
# on a restart, on a late series and on CrashLoopBackOff, and not for a
# healthy pod or another container, workload or namespace. PROMTOOL names the
# binary; CI sets SANDBOX_MATERIAL_ALERTS_REQUIRE_PROMTOOL=1 in its promtool
# step, so a missing binary fails there instead of reading as a pass.
operator=(--api-versions monitoring.coreos.com/v1
  --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]')
alert_kinds() {
  { helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "$@" --show-only templates/sandbox/supervisor-alerts.yaml 2>/dev/null || true; } \
    | { grep -E '^kind: ' || true; } | tr '\n' ' '
}
got="$(alert_kinds "${supervisor[@]}" "${operator[@]}")"
[ "$got" = "kind: PrometheusRule " ] || { echo "supervisor alerts: want one PrometheusRule by default, got '$got'" >&2; exit 1; }
got="$(alert_kinds "${supervisor[@]}" "${operator[@]}" --set sandboxKubernetes.supervisor.alerts.prometheusRule.enabled=false)"
[ -z "$got" ] || { echo "supervisor alerts: want nothing with the rule off, got '$got'" >&2; exit 1; }
got="$(alert_kinds "${supervisor[@]}")"
[ -z "$got" ] || { echo "supervisor alerts: want nothing without the Operator API, got '$got'" >&2; exit 1; }
got="$(alert_kinds "${operator[@]}")"
[ -z "$got" ] || { echo "supervisor alerts: want nothing without the supervisor, got '$got'" >&2; exit 1; }
if helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" "${operator[@]}" \
    --set sandboxKubernetes.supervisor.alerts.prometheusRule.window=15 > "$work/invalid" 2>&1; then
  echo 'supervisor alerts: a window that is not a duration was accepted' >&2; exit 1
fi
grep -Fq 'sandboxKubernetes.supervisor.alerts.prometheusRule.window' "$work/invalid"
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" "${operator[@]}" \
  --set-json 'sandboxKubernetes.supervisor.alerts.prometheusRule.labels={"release":"prometheus"}' \
  --show-only templates/sandbox/supervisor-alerts.yaml > "$work/alerts-labels.yaml"
grep -Fq 'release: prometheus' "$work/alerts-labels.yaml"
helm template --api-versions cert-manager.io/v1 sandbox "$chart" "${base[@]}" "${supervisor[@]}" "${operator[@]}" \
  --show-only templates/sandbox/supervisor-alerts.yaml > "$work/alerts.yaml"
python3 - "$work/alerts.yaml" "$work/rules.yaml" <<'PYTEST'
import sys, yaml
rules = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d.get('kind') == 'PrometheusRule']
assert len(rules) == 1, rules
rule = rules[0]['spec']['groups'][0]['rules'][0]
assert rule['alert'] == 'EliteaSandboxMaterialPreparationFailing'
expr = rule['expr']
assert 'kube_pod_init_container_status_restarts_total' in expr
assert 'kube_pod_init_container_status_waiting_reason' in expr and 'reason="CrashLoopBackOff"' in expr
assert 'terminated_reason' not in expr
assert expr.count('container="prepare-material"') == 4 and expr.count('namespace="platform"') == 4
assert rule['annotations']['runbook_url'].endswith('/deployment/security-signals-runbook/#eliteasandboxmaterialpreparationfailing')
yaml.safe_dump({'groups': rules[0]['spec']['groups']}, open(sys.argv[2], 'w'))
PYTEST
PROMTOOL="${PROMTOOL:-promtool}"
if command -v "$PROMTOOL" >/dev/null 2>&1; then
  cp deploy/helm/tests/fixtures/sandbox-material-alerts.test.yaml "$work/sandbox-material-alerts.test.yaml"
  "$PROMTOOL" check rules "$work/rules.yaml"
  "$PROMTOOL" test rules "$work/sandbox-material-alerts.test.yaml"
elif [ "${SANDBOX_MATERIAL_ALERTS_REQUIRE_PROMTOOL:-0}" = "1" ]; then
  echo "SANDBOX_MATERIAL_ALERTS_REQUIRE_PROMTOOL=1 and $PROMTOOL is not available" >&2; exit 1
else
  echo 'supervisor alerts: render checks passed; promtool tests skipped (set PROMTOOL to a promtool binary)' >&2
fi
echo 'Kubernetes sandbox and optional Python preparation rendering checks passed'
