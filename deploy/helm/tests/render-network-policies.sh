#!/usr/bin/env bash
# render-network-policies.sh — the default-deny NetworkPolicies of the elitea
# chart (templates/main/networkpolicy.yaml, templates/worker/networkpolicy.yaml,
# templates/sandbox/supervisor-networkpolicy.yaml).
#
# What is enforced, asserted on the RENDERED manifests:
#
#   elitea-main      HTTP 8080 admits only the operator-declared peers — no
#                    provider pod (#1359 U5: every provider call is gRPC on
#                    the platform listener now); the control, output and
#                    content listeners admit the worker pods only; the
#                    platform listener (#1359, which replaced the
#                    platform-edge proxy) admits the worker, DeepWiki and
#                    Inventory — and no edge pod or platform-edge policy is
#                    rendered any more.
#   worker           no inbound traffic at all. Egress (#2951): DNS,
#                    elitea-main's runtime listeners, NATS 4222 and the
#                    declared PostgreSQL by selector or block, and the public
#                    internet minus RFC 1918, link-local, CGNAT, unique-local
#                    and the cluster ranges; mode proxy renders no public rule.
#   scheduler        no inbound except its health port from probeFrom and
#                    metricsFrom (#2952).
#   llmGateway       gRPC from elitea-main only, 8083 from probeFrom and
#                    metricsFrom; its egress policy is on by default with the
#                    same public carve-out (#2952).
#   otelCollector    OTLP from the chart's own sender pods only (#2952).
#   pgbouncer        its port from the chart's database clients only (#2952).
#   sandbox          the supervisor ports admit the worker and elitea-main only.
#   deepwiki         one port (#1359), the gRPC listener that serves the
#                    provider SPI and the platform service: declared, served,
#                    exposed and admitted together, to elitea-main only; no
#                    HTTP SPI port is left.
#   inventory        the same shape as deepwiki.
#
# A policy is only as good as the labels it selects, so every selector here is
# matched against the labels of the pod templates the chart ACTUALLY renders:
# a policy that selects no pod, or another workload's pods, fails the script.
# The two guards (disabled without externallyManaged; ingress enabled without a
# declared peer) are asserted in both directions.
#
# Usage: deploy/helm/tests/render-network-policies.sh
# Needs: helm, python3 with PyYAML. No cluster, no network.
set -euo pipefail
# Every `helm template` here starts from the pre-S10 feature switches
# (fixtures/features-off.yaml: runtime, worker, vector, Qdrant, DeepWiki and
# Inventory off), prepended so that any values file or --set a render names
# wins; each render turns on what it tests. render-default-on.sh covers the
# shipped defaults.
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
_helm_bin="${HELM:-helm}"
# SHIPPED_DEFAULTS=1 skips the prepend, for a profile that states every
# switch itself on top of the shipped defaults (values-kind.yaml).
helm() {
  if [ "${1:-}" = template ] && [ -z "${SHIPPED_DEFAULTS:-}" ]; then
    shift; command "$_helm_bin" template -f "$FEATURES_OFF" "$@"
  else command "$_helm_bin" "$@"; fi
}
HELM=helm

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

for tool in helm python3; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-network-policies.sh needs $tool on PATH" >&2; exit 2; }
done

POSTURE=(--set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
         --set-string llmGateway.egressPosture=public-unrestricted)
NS=(--namespace elitea)
# The install-time decision the chart demands: nothing outside the chart reaches
# elitea-main. Renders that exercise other things state it; the guard section
# below renders without it.
NOEXT=(--set networkPolicies.main.noExternalIngress=true)
STANDALONE=(-f "$CHART/values-standalone.yaml")
WORKER=(--set worker.enabled=true --set main.runtime.indexIngestDispatch.enabled=false --set-string main.runtime.indexIngestDispatch.commandStream=)
SUPERVISOR=(--set sandboxKubernetes.enabled=true
  --set sandboxKubernetes.executionNamespace=code-execution
  --set sandboxKubernetes.supervisor.enabled=true
  --set sandboxKubernetes.supervisor.materialSecret=sandbox-material
  --set 'sandboxKubernetes.supervisor.profiles[0].file=deno.json'
  --set 'sandboxKubernetes.supervisor.profiles[0].port=9446'
  --set 'sandboxKubernetes.supervisor.profiles[1].file=rust.json'
  --set 'sandboxKubernetes.supervisor.profiles[1].port=9447'
  --set sandboxKubernetes.supervisor.image=registry/supervisor@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa)
# The native engines keep their vectors in elitea-vector (ADR-0031): the
# chart refuses a native runner without one. An external one, named by URL,
# keeps this chart's own vector policies out of the sets asserted below.
DEEPWIKI=(--set deepwiki.enabled=true
  --set deepwiki.env.ELITEA_DEEPWIKI_VECTOR_URL=https://vector.elsewhere.invalid:9470
  --set deepwiki.env.ELITEA_DEEPWIKI_GIT_ALLOWLIST=github.com
  --set main.fileConfig.deepwikiClientMaterial.enabled=true
  --set main.fileConfig.deepwikiClientMaterial.secretName=elitea-main-deepwiki-client-tls
  --set main.env.ELITEA_DEEPWIKI_ENABLED=true
  --set main.env.ELITEA_DEEPWIKI_GIT_ALLOWLIST=github.com
  --set main.env.ELITEA_DEEPWIKI_CLIENT_CERT_FILE=/run/elitea-deepwiki/tls.crt
  --set main.env.ELITEA_DEEPWIKI_CLIENT_KEY_FILE=/run/elitea-deepwiki/tls.key
  --set main.env.ELITEA_DEEPWIKI_CA_FILE=/run/elitea-deepwiki/ca.crt)
INVENTORY=(--set inventory.enabled=true
  --set inventory.env.ELITEA_INVENTORY_VECTOR_URL=https://vector.elsewhere.invalid:9470
  --set inventory.env.ELITEA_INVENTORY_GIT_ALLOWLIST=github.com
  --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.secretName=elitea-inventory-db
  --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.key=url
  --set main.fileConfig.inventoryClientMaterial.enabled=true
  --set main.fileConfig.inventoryClientMaterial.secretName=elitea-main-inventory-client-tls
  --set main.env.ELITEA_INVENTORY_ENABLED=true
  --set main.env.ELITEA_INVENTORY_GIT_ALLOWLIST=github.com
  --set main.env.ELITEA_INVENTORY_CLIENT_CERT_FILE=/run/elitea-inventory/tls.crt
  --set main.env.ELITEA_INVENTORY_CLIENT_KEY_FILE=/run/elitea-inventory/tls.key
  --set main.env.ELITEA_INVENTORY_CA_FILE=/run/elitea-inventory/ca.crt)

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

render() { # render <name> <args...> -> $WORK/<name>.yaml
  local name="$1"; shift
  helm template --api-versions cert-manager.io/v1 elitea "$CHART" "${NS[@]}" "${POSTURE[@]}" "$@" > "$WORK/$name.yaml" 2> "$WORK/$name.err" \
    || { fail "$name does not render: $(tail -3 "$WORK/$name.err" | tr '\n' ' ')"; return 1; }
}

# ── 1. The policies, against the pods the chart renders ──────────────────────
# check <name> <worker> <supervisor> <deepwiki: 0|1> <inventory: 0|1>
check() {
  python3 - "$WORK/$1.yaml" "$1" "$2" "$3" "$4" "$5" "${EXPECT_GRPC:-}" "${EXPECT_INV_GRPC:-}" <<'PY'
import os, sys, yaml

path, name, worker, sup, deepwiki, inventory = sys.argv[1:7]
expect_grpc = sys.argv[7] if len(sys.argv) > 7 else ""
expect_inv_grpc = sys.argv[8] if len(sys.argv) > 8 else ""
worker, sup, deepwiki, inventory = worker == "1", sup == "1", deepwiki == "1", inventory == "1"
docs = [d for d in yaml.safe_load_all(open(path)) if d]
bad = []
count = 0

def check(cond, msg):
    global count
    count += 1
    if not cond:
        bad.append(msg)

# Every pod template the chart renders, keyed by workload.
pods = {}
for d in docs:
    kind = d["kind"]
    if kind in ("Deployment", "StatefulSet", "Job"):
        pods[f'{kind}/{d["metadata"]["name"]}'] = d["spec"]["template"]["metadata"].get("labels", {})
    elif kind == "CronJob":
        pods[f'CronJob/{d["metadata"]["name"]}'] = d["spec"]["jobTemplate"]["spec"]["template"]["metadata"].get("labels", {})
    elif kind == "Pod" and (d["metadata"].get("annotations") or {}).get("helm.sh/hook") != "test":
        # A `helm test` Pod (the qdrant subchart ships one) is not installed.
        pods[f'Pod/{d["metadata"]["name"]}'] = d["metadata"].get("labels", {})

def selects(match_labels):
    return sorted(n for n, l in pods.items() if all(l.get(k) == v for k, v in match_labels.items()))

policies = {d["metadata"]["name"]: d for d in docs if d["kind"] == "NetworkPolicy"
            and d["metadata"]["name"].endswith("-netpol")}
deployments = {d["metadata"]["name"]: d for d in docs if d["kind"] == "Deployment"}

MAIN, WORKER, SUP = "Deployment/elitea-main", "Deployment/elitea-worker", "Deployment/elitea-sandbox-supervisor"
DW, INV = "Deployment/elitea-deepwiki", "Deployment/elitea-inventory"

expected = {"elitea-main-netpol": MAIN}
if worker:
    expected["elitea-worker-netpol"] = WORKER
if sup:
    expected["elitea-sandbox-supervisor-netpol"] = SUP
if deepwiki:
    expected["elitea-deepwiki-netpol"] = DW
if inventory:
    expected["elitea-inventory-netpol"] = INV
# elitea-web is behind elitea-main (#1359 P3): wherever the chart renders it,
# it gets a policy of its own.
WEB = "Deployment/elitea-web"
if WEB in pods:
    expected["elitea-web-netpol"] = WEB
# elitea-vector and the bundled Qdrant (S10: on by default) carry policies of
# their own; render-vector.sh asserts their rules.
VEC, QDRANT = "Deployment/elitea-vector", "StatefulSet/elitea-vectordb"
if VEC in pods:
    expected["elitea-vector-netpol"] = VEC
if QDRANT in pods:
    expected["elitea-vectordb-netpol"] = QDRANT
# #2952: the scheduler, the LLM gateway, the OTel collector and PgBouncer
# carry an ingress policy wherever the chart renders them.
SCHED, GW, OTEL, PGB = "Deployment/elitea-scheduler", "Deployment/elitea-llm-gateway", "Deployment/elitea-otel-collector", "Deployment/elitea-pgbouncer"
for pname, target in (("elitea-scheduler-netpol", SCHED), ("elitea-llm-gateway-netpol", GW),
                      ("elitea-otel-collector-netpol", OTEL), ("elitea-pgbouncer-netpol", PGB)):
    if target in pods:
        expected[pname] = target
# The egress proxy's own boundary (render-egress-proxy.sh asserts its rules).
if "Deployment/elitea-egress-proxy" in pods:
    expected["elitea-egress-proxy-netpol"] = "Deployment/elitea-egress-proxy"
check(sorted(policies) == sorted(expected), f"policy set {sorted(policies)} != {sorted(expected)}")

for pname, target in expected.items():
    pol = policies.get(pname)
    if pol is None:
        continue
    sel = pol["spec"]["podSelector"].get("matchLabels") or {}
    check(bool(sel), f"{pname}: empty podSelector would select every pod")
    # A provider's one-shot migration Job carries the provider's selector
    # labels: the same workload family, not a second pod to protect.
    selected = [n for n in selects(sel) if not n.endswith("-migrate")]
    check(selected == [target], f"{pname}: selects {selected}, want only {target}")
    check(pol["metadata"].get("namespace", "elitea") == "elitea", f"{pname}: wrong namespace")

def peer_targets(rule, where):
    """Resolve each from-peer to the workload(s) it matches; every peer must be an
    in-namespace pod peer that selects exactly one real rendered workload."""
    out = []
    for p in rule.get("from", []):
        ns = (p.get("namespaceSelector") or {}).get("matchLabels") or {}
        ps = (p.get("podSelector") or {}).get("matchLabels") or {}
        check(ns == {"kubernetes.io/metadata.name": "elitea"}, f"{where}: peer {p} is not pinned to the release namespace")
        # A provider's one-shot migration Job carries the provider's selector
        # labels; it is the same workload family, not a second client.
        t = [n for n in (selects(ps) if ps else []) if not n.endswith("-migrate")]
        check(len(t) == 1, f"{where}: peer {p} selects {t}, want exactly one rendered workload")
        out += t
    return sorted(out)

def rules_by_ports(rules, where):
    out = {}
    for r in rules:
        check(len(r.get("from", r.get("to", []))) > 0, f"{where}: rule {r} has no peers (an empty peer list admits everyone)")
        key = tuple(sorted(int(p["port"]) for p in r.get("ports", [])))
        check(bool(key), f"{where}: rule {r} has no ports (admits every port)")
        out[key] = r
    return out

# ── elitea-main ──────────────────────────────────────────────────────────────
main = policies.get("elitea-main-netpol")
if main:
    spec = main["spec"]
    check(spec["policyTypes"] == ["Ingress"], "main: policyTypes must be Ingress only")
    by = rules_by_ports(spec.get("ingress") or [], "main")
    # No platform-edge pod exists any more (#1359): nothing named after it
    # may render, and nothing reaches 8080 on its behalf.
    check(not any("platform-edge" in n for n in pods), "a platform-edge workload is still rendered")
    # No provider pod on 8080 (#1359 U5): DeepWiki's artifact hop and
    # Inventory's test_tool hop are gRPC on the platform listener now, and
    # these renders declare no operator peer.
    want_http = []
    http = by.get((8080,))
    check(http is not None or not want_http, "main: no rule for 8080")
    check(http is None or want_http, "main: 8080 rule without a peer")
    if http:
        got = peer_targets(http, "main:8080")
        check(got == want_http, f"main:8080 admits {got}, want {want_http}")
        check(WORKER not in got, "main:8080 must not admit the worker")
        check(DW not in got and INV not in got, "main:8080 must not admit a provider pod")
    # runtime listeners: exactly the ports the Deployment declares. control,
    # output and content admit the worker only; the platform listener admits
    # the worker, DeepWiki and Inventory.
    ctr = deployments["elitea-main"]["spec"]["template"]["spec"]["containers"][0]["ports"]
    rt = sorted(p["containerPort"] for p in ctr if p["name"].startswith("runtime-") and p["name"] != "runtime-plat")
    plat = [p["containerPort"] for p in ctr if p["name"] == "runtime-plat"]
    # The platform listener also opens with the runtime off when the LLM
    # gateway resolves provider credentials on it (issue #2973).
    gateway_platform = GW in pods and bool(plat)
    check(bool(rt) == bool(plat) or (gateway_platform and not rt), f"main: declares runtime ports {rt} but platform listener {plat}")
    rts = [k for k in by if k != (8080,) and k != tuple(plat)]
    # The providers' hosts and engines make every call to elitea-main over
    # gRPC on the platform listener (#1359 U2/U5): models, artifacts and
    # Inventory's source tools. Both are admitted there whenever they run.
    want_platform = sorted(([WORKER] if worker else [])
                           + ([DW] if deepwiki and plat else [])
                           + ([INV] if inventory and plat else [])
                           + ([GW] if gateway_platform else []))
    # elitea-vector reaches the CONTROL listener alone, for token
    # introspection (ADR-0031), in a rule of its own.
    control = [p["containerPort"] for p in ctr if p["name"] == "runtime-control"]
    vec_rule = by.get(tuple(control)) if (VEC in pods and control and not worker) else None
    if vec_rule is not None:
        check(peer_targets(vec_rule, "main:control") == [VEC], "main: the control-only rule must admit elitea-vector only")
        rts = [k for k in rts if k != tuple(control)]
    if rt and worker:
        check(rts == [tuple(rt)], f"main: runtime rule ports {rts}, want {[tuple(rt)]}")
        if rts:
            check(peer_targets(by[rts[0]], "main:runtime") == [WORKER], "main: runtime listeners must admit the worker only")
    else:
        check(not rts, f"main: unexpected rules for ports {rts} (runtime={rt}, worker={worker})")
    platform_rule = by.get(tuple(plat)) if plat else None
    if want_platform:
        check(platform_rule is not None, f"main: no rule for the platform listener {plat}")
        if platform_rule:
            got = peer_targets(platform_rule, "main:platform")
            check(got == want_platform, f"main:platform admits {got}, want {want_platform}")
    else:
        check(platform_rule is None, f"main: platform listener rule without a peer")
    check(sorted(k for r in by for k in r) == sorted(([8080] if want_http else []) + (rt if worker else [])
                                                      + (control if vec_rule is not None else []) + (plat if want_platform else [])),
          "main: ports admitted are not exactly 8080 + runtime + platform")

# ── elitea-web ───────────────────────────────────────────────────────────────
# The browser edge is elitea-main (ELITEA_WEB_UPSTREAM): it is the only peer on
# the SPA's port. The gateway or ingress controller is never admitted here,
# because the Ingress / HTTPRoute names elitea-main alone; these renders
# declare no web.extraIngressFrom.
web = policies.get("elitea-web-netpol")
if web:
    spec = web["spec"]
    check(spec["policyTypes"] == ["Ingress"], "web: policyTypes must be Ingress only")
    rules = spec.get("ingress") or []
    check(len(rules) == 1, f"web: {len(rules)} ingress rules, want one")
    if rules:
        check([p["port"] for p in rules[0]["ports"]] == ["http"], f"web: ports {rules[0]['ports']}, want the container's http port only")
        check(peer_targets(rules[0], "web:http") == [MAIN], "web: the SPA port must admit elitea-main only")
    env = {e["name"]: e.get("value") for e in deployments["elitea-main"]["spec"]["template"]["spec"]["containers"][0].get("env", [])}
    check(env.get("ELITEA_WEB_UPSTREAM") == "http://elitea-web:80", f"main: ELITEA_WEB_UPSTREAM is {env.get('ELITEA_WEB_UPSTREAM')!r}; the policy admits main because main relays to web")

# ── the providers (deepwiki, inventory) ─────────────────────────────────────
# One port each (#1359): the gRPC listener (provider SPI + platform service),
# declared, configured, exposed and admitted together, to elitea-main only.
for key, want_port in (("deepwiki", expect_grpc), ("inventory", expect_inv_grpc)):
    pol = policies.get(f"elitea-{key}-netpol")
    if not pol:
        continue
    spec = pol["spec"]
    check(spec["policyTypes"] == ["Ingress"], f"{key}: policyTypes must be Ingress only")
    by = rules_by_ports(spec["ingress"], key)
    ctr = deployments[f"elitea-{key}"]["spec"]["template"]["spec"]["containers"][0]
    declared = {p["name"]: p["containerPort"] for p in ctr["ports"]}
    grpc_port = declared.get("platform-grpc")
    admin_port = declared.get("admin")
    check(list(declared) == ["platform-grpc", "admin"], f"{key}: container ports {declared}, want the gRPC listener and the admin port (no HTTP SPI)")
    # The admin port (/healthz, /readyz) is admitted only from the probe peers
    # (networkPolicies.probeFrom), and only when there are any: no in-cluster
    # workload, elitea-main included, reaches it.
    probe_rules = [r for r in spec["ingress"] if [p["port"] for p in r["ports"]] == [admin_port]]
    want_admitted = [(grpc_port,)] + ([(admin_port,)] if probe_rules else [])
    check(sorted(by) == sorted(want_admitted), f"{key}: ports admitted {sorted(by)}, want {want_admitted}")
    for rule in probe_rules:
        check(all("podSelector" not in peer for peer in rule["from"]), f"{key}: the admin port admits a workload: {rule['from']}")
    ctr_env = {e["name"]: e.get("value") for e in ctr.get("env", [])}
    check(ctr_env.get(f"ELITEA_{key.upper()}_ADMIN_ADDR") == f":{admin_port}", f"{key}: the admin address does not match the admin port {admin_port}")
    for k, rule in by.items():
        if k == (admin_port,):
            continue
        check(peer_targets(rule, f"{key}:{k}") == [MAIN], f"{key}:{k} must admit elitea-main only")
    env = {e["name"]: e.get("value") for e in ctr.get("env", [])}
    service = [d for d in docs if d["kind"] == "Service" and d["metadata"]["name"] == f"elitea-{key}-svc"][0]
    service_ports = {p["name"]: p for p in service["spec"]["ports"]}
    K = key.upper()
    check(env.get(f"ELITEA_{K}_PLATFORM_CLIENTS"), f"{key}: the gRPC port is declared with no allowed clients")
    check(env.get(f"ELITEA_{K}_PLATFORM_GRPC_ADDR") == f":{grpc_port}", f"{key}: the gRPC address is {env.get(f'ELITEA_{K}_PLATFORM_GRPC_ADDR')}")
    check(list(service_ports) == ["platform-grpc"] and service_ports["platform-grpc"]["targetPort"] == "platform-grpc",
          f"{key}: the Service ports are {list(service_ports)}, want platform-grpc only")
    if want_port:
        check(str(grpc_port) == want_port, f"{key}: gRPC port {grpc_port}, expected {want_port}")

# ── worker ───────────────────────────────────────────────────────────────────
PUBLIC_EXCEPT = {"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "127.0.0.0/8"}
PUBLIC_EXCEPT6 = {"fc00::/7", "fe80::/10"}
CLUSTER = {"10.244.0.0/16", "10.96.0.0/12"}  # features-off.yaml / operator-values.yaml

def ipblocks(rule):
    return [p["ipBlock"] for p in rule.get("to", []) if "ipBlock" in p]

def public_rules(rules):
    return [r for r in rules if any(b["cidr"] in ("0.0.0.0/0", "::/0") for b in ipblocks(r))]

def check_public(rules, where):
    pub = public_rules(rules)
    check(len(pub) == 1, f"{where}: {len(pub)} public rules, want one")
    for r in pub:
        blocks = {b["cidr"]: set(b.get("except", [])) for b in ipblocks(r)}
        check("0.0.0.0/0" in blocks and PUBLIC_EXCEPT | CLUSTER <= blocks.get("0.0.0.0/0", set()),
              f"{where}: the IPv4 public rule excepts {sorted(blocks.get('0.0.0.0/0', []))}, missing {sorted((PUBLIC_EXCEPT | CLUSTER) - blocks.get('0.0.0.0/0', set()))}")
        check("::/0" in blocks and PUBLIC_EXCEPT6 <= blocks.get("::/0", set()), f"{where}: the IPv6 public rule does not except {sorted(PUBLIC_EXCEPT6)}")
        check(sorted(int(p["port"]) for p in r.get("ports", [])) == [443], f"{where}: public rule ports {r.get('ports')}, want 443 only")
    return pub

def selector_rules(rules, workload):
    # Rules whose peers select the given rendered workload, in this namespace.
    out = []
    for r in rules:
        for p in r.get("to", []):
            ns = (p.get("namespaceSelector") or {}).get("matchLabels") or {}
            ps = (p.get("podSelector") or {}).get("matchLabels") or {}
            if ns == {"kubernetes.io/metadata.name": "elitea"} and ps and workload in selects(ps):
                out.append(r)
    return out

def ports_of(rules):
    return sorted({int(p["port"]) for r in rules for p in r.get("ports", [])})

def check_dns(rules, where):
    dns = [r for r in rules if any(((p.get("podSelector") or {}).get("matchLabels") or {}) == {"k8s-app": "kube-dns"} for p in r.get("to", []))]
    check(len(dns) == 1 and ports_of(dns) == [53], f"{where}: DNS rule {dns}")

def check_no_empty(rules, where):
    for r in rules:
        check(r.get("to"), f"{where}: egress rule {r} has no peers (admits every destination)")

def check_postgres(rules, where):
    pg = [r for r in rules if {"cidr": "10.20.0.5/32"} in ipblocks(r)]
    check(len(pg) == 1 and ports_of(pg) == [5432], f"{where}: the declared PostgreSQL rule is {pg}")

NATS = "StatefulSet/elitea-nats"
wp = policies.get("elitea-worker-netpol")
if wp:
    spec = wp["spec"]
    check(spec["policyTypes"] == ["Ingress", "Egress"], f"worker: policyTypes {spec['policyTypes']}, want [Ingress, Egress]")
    check(not spec.get("ingress"), "worker: ingress must have no rules (deny all inbound)")
    eg = spec.get("egress") or []
    check_no_empty(eg, "worker")
    check_dns(eg, "worker")
    check_postgres(eg, "worker")
    if NATS in pods:
        check(ports_of(selector_rules(eg, NATS)) == [4222], f"worker: NATS admitted on {ports_of(selector_rules(eg, NATS))}, want [4222]")
    if deployments["elitea-main"]["spec"]["template"]["spec"]["containers"][0]["ports"] and any(
            p["name"].startswith("runtime-") for p in deployments["elitea-main"]["spec"]["template"]["spec"]["containers"][0]["ports"]):
        check(ports_of(selector_rules(eg, MAIN)) == [9443, 9444, 9445, 9446], f"worker: elitea-main admitted on {ports_of(selector_rules(eg, MAIN))}, want 9443-9446")
    if sup:
        check(ports_of(selector_rules(eg, SUP)) == [9446, 9447], f"worker: supervisor admitted on {ports_of(selector_rules(eg, SUP))}")
    for other in (WEB, GW, SCHED, DW, INV, "StatefulSet/elitea-vectordb"):
        if other in pods:
            check(not selector_rules(eg, other), f"worker: egress admits {other}, which it never calls")
    if os.environ.get("EXPECT_WORKER_MODE") == "proxy":
        check(not public_rules(eg), "worker: mode proxy must render no public rule")
        check(len(selector_rules(eg, "Deployment/elitea-egress-proxy")) == 1, "worker: mode proxy must admit the egress proxy")
        # Only the named peers: every rule is DNS, an in-namespace workload, or
        # the declared PostgreSQL block.
        for r in eg:
            for p in r.get("to", []):
                check("ipBlock" not in p or p["ipBlock"] == {"cidr": "10.20.0.5/32"}, f"worker: mode proxy admits the block {p}")
    else:
        check_public(eg, "worker")

# ── worker egress through the proxy (#2989) ──────────────────────────────────
def env_of(name):
    containers = deployments.get(name, {}).get("spec", {}).get("template", {}).get("spec", {}).get("containers", [])
    return {e["name"]: e.get("value") for c in containers[:1] for e in c.get("env", []) or []}

def proxy_clients():
    pp = policies.get("elitea-egress-proxy-netpol")
    if not pp:
        return []
    out = []
    for r in pp["spec"].get("ingress", []):
        for p in r.get("from", []):
            ns = (p.get("namespaceSelector") or {}).get("matchLabels") or {}
            ps = (p.get("podSelector") or {}).get("matchLabels") or {}
            if ns == {"kubernetes.io/metadata.name": "elitea"} and ps:
                out += selects(ps)
    return sorted(out)

if worker:
    proxied = os.environ.get("EXPECT_WORKER_MODE") == "proxy"
    check(env_of("elitea-worker").get("ELITEA_WORKER_EGRESS_PROXY") == ("true" if proxied else "false"),
          f"worker: ELITEA_WORKER_EGRESS_PROXY {env_of('elitea-worker').get('ELITEA_WORKER_EGRESS_PROXY')!r}, want {proxied}")
    check(env_of("elitea-main").get("ELITEA_WORKER_EGRESS_PROXY") == ("true" if proxied else None),
          f"main: ELITEA_WORKER_EGRESS_PROXY {env_of('elitea-main').get('ELITEA_WORKER_EGRESS_PROXY')!r}, want it only in mode proxy")
    check((WORKER in proxy_clients()) == proxied,
          f"egress proxy: admits the worker pods = {WORKER in proxy_clients()}, want {proxied}")

# ── scheduler, LLM gateway, OTel collector, PgBouncer (#2952) ────────────────
sp_ = policies.get("elitea-scheduler-netpol")
if sp_:
    spec = sp_["spec"]
    check(spec["policyTypes"] == ["Ingress"], "scheduler: policyTypes must be Ingress only")
    # These renders declare no probeFrom / metricsFrom: nothing may connect.
    check(not spec.get("ingress"), f"scheduler: ingress {spec.get('ingress')}, want none (no probe or metrics peer declared)")

gp = policies.get("elitea-llm-gateway-netpol")
if gp:
    spec = gp["spec"]
    check(spec["policyTypes"] == ["Ingress"], "llmGateway: policyTypes must be Ingress only")
    by = rules_by_ports(spec.get("ingress") or [], "llmGateway")
    check(list(by) == [(8443,)], f"llmGateway: ports admitted {list(by)}, want only the gRPC port 8443")
    if (8443,) in by:
        check(peer_targets(by[(8443,)], "llmGateway:grpc") == [MAIN], "llmGateway: the gRPC port must admit elitea-main only")
    gwe = [d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "elitea-llm-gateway-egress"]
    check(len(gwe) == 1, "llmGateway: the egress policy is not on by default")
    if gwe:
        espec = gwe[0]["spec"]
        check(espec["policyTypes"] == ["Egress"], "llmGateway egress: policyTypes must be Egress")
        check(sorted(selects(espec["podSelector"]["matchLabels"])) == [GW], "llmGateway egress: selects the wrong pods")
        eg = espec.get("egress") or []
        check_no_empty(eg, "llmGateway egress")
        check_dns(eg, "llmGateway egress")
        check_postgres(eg, "llmGateway egress")
        check_public(eg, "llmGateway egress")
        if NATS in pods:
            check(ports_of(selector_rules(eg, NATS)) == [4222], "llmGateway egress: NATS must be admitted on 4222")
        # The gateway calls elitea-main's platform listener only, for
        # ProviderCredentialService (issue #2973).
        main_ports = ports_of(selector_rules(eg, MAIN))
        check(main_ports == [9446], f"llmGateway egress: elitea-main admitted on {main_ports}, want only the platform listener 9446")

op = policies.get("elitea-otel-collector-netpol")
if op:
    spec = op["spec"]
    check(spec["policyTypes"] == ["Ingress"], "otelCollector: policyTypes must be Ingress only")
    rules = spec.get("ingress") or []
    # otelCollector.mtls.enabled (true by default, #3649): the senders reach
    # the gRPC port only, and the HTTP port is elitea-main's browser relay
    # alone. Plaintext (mtls false): one rule, both ports.
    cms = {d["metadata"]["name"]: d for d in docs if d["kind"] == "ConfigMap"}
    otel_cfg = (cms.get("elitea-otel-collector-config") or {}).get("data", {}).get("otel-collector-config.yaml", "")
    otel_mtls = "client_ca_file" in otel_cfg
    if otel_mtls:
        by_port = {tuple(sorted(int(p["port"]) for p in r["ports"])): r for r in rules}
        check(len(rules) == 2 and sorted(by_port) == [(4317,), (4318,)], f"otelCollector (mTLS): rules {rules}")
        relay = (by_port.get((4318,)) or {}).get("from") or []
        check(len(relay) == 1 and (relay[0].get("podSelector") or {}).get("matchLabels", {}).get("app.kubernetes.io/name") == "elitea-main",
              f"otelCollector (mTLS): the HTTP port admits {relay}, want elitea-main only")
        sender_rule = by_port.get((4317,))
    else:
        check(len(rules) == 1 and sorted(int(p["port"]) for p in rules[0]["ports"]) == [4317, 4318], f"otelCollector: rules {rules}")
        sender_rule = rules[0] if rules else None
    if sender_rule:
        senders = set()
        for peer in sender_rule["from"]:
            ps = peer.get("podSelector") or {}
            names = next((e["values"] for e in ps.get("matchExpressions", []) if e["key"] == "app.kubernetes.io/name" and e["operator"] == "In"), [])
            check(peer.get("namespaceSelector") == {"matchLabels": {"kubernetes.io/metadata.name": "elitea"}}, f"otelCollector: peer {peer} not pinned to the namespace")
            # With mTLS the egress proxy exports too: its own one-name peer.
            proxy_peer = otel_mtls and ps.get("matchLabels") == {"app.kubernetes.io/instance": "elitea", "app.kubernetes.io/name": "elitea-egress-proxy"}
            if proxy_peer:
                names = ["elitea-egress-proxy"]
            check((ps.get("matchLabels") == {"app.kubernetes.io/instance": "elitea"} and names) or proxy_peer, f"otelCollector: peer {peer} is not the chart's senders")
            senders |= {n for n, l in pods.items() if l.get("app.kubernetes.io/instance") == "elitea" and l.get("app.kubernetes.io/name") in names}
        want = {n for n in (MAIN, SCHED, GW, WORKER, DW, INV, VEC) if n in pods}
        if otel_mtls and "Deployment/elitea-egress-proxy" in pods:
            want.add("Deployment/elitea-egress-proxy")
        got = {n for n in senders if not n.endswith("-migrate") and not n.startswith(("Job/", "CronJob/"))}
        check(got == want, f"otelCollector: admits {sorted(got)}, want {sorted(want)}")
        for n in (WEB, "Deployment/elitea-otel-collector", "StatefulSet/elitea-nats", QDRANT):
            check(n not in senders, f"otelCollector: admits {n}, which exports no traces")

pb = policies.get("elitea-pgbouncer-netpol")
if pb:
    spec = pb["spec"]
    check(spec["policyTypes"] == ["Ingress"], "pgbouncer: policyTypes must be Ingress only")
    rules = spec.get("ingress") or []
    check(len(rules) == 1 and [int(p["port"]) for p in rules[0]["ports"]] == [6432], f"pgbouncer: rules {rules}")
    if rules:
        admitted = set()
        for peer in rules[0]["from"]:
            ps = peer.get("podSelector") or {}
            check(peer.get("namespaceSelector") == {"matchLabels": {"kubernetes.io/metadata.name": "elitea"}}, f"pgbouncer: peer {peer} not pinned to the namespace")
            names = next((e["values"] for e in ps.get("matchExpressions", []) if e["key"] == "app.kubernetes.io/name"), None)
            for n, l in pods.items():
                if all(l.get(k) == v for k, v in (ps.get("matchLabels") or {}).items()) and (names is None or l.get("app.kubernetes.io/name") in names):
                    admitted.add(n)
        for n in (MAIN, SCHED, GW, "Job/elitea-main-migrate"):
            if n in pods:
                check(n in admitted, f"pgbouncer: {n} reads the database Secret but is not admitted")
        for n in (WEB, "Deployment/elitea-otel-collector", VEC, QDRANT, "StatefulSet/elitea-nats", PGB):
            check(n not in admitted, f"pgbouncer: admits {n}, which has no database credential")

# ── sandbox supervisor ───────────────────────────────────────────────────────
sp = policies.get("elitea-sandbox-supervisor-netpol")
if sp:
    spec = sp["spec"]
    check(spec["policyTypes"] == ["Ingress"], "supervisor: policyTypes must be Ingress only")
    by = rules_by_ports(spec["ingress"], "supervisor")
    check(list(by) == [(9446, 9447)], f"supervisor: ports {list(by)}, want the profile ports")
    if by:
        got = peer_targets(next(iter(by.values())), "supervisor")
        check(got == sorted([WORKER, MAIN]), f"supervisor admits {got}, want worker + main")

if bad:
    print(f"{name}: {len(bad)} failed of {count}")
    for b in bad:
        print("  FAIL:", b)
    sys.exit(1)
print(f"{name}: {count} assertions, {len(policies)} policies")
PY
}

run() { # run <name> <worker> <supervisor> <deepwiki> <inventory> -- <helm args>
  local name="$1" w="$2" s="$3" d="$4" i="$5"; shift 6
  # values-kind.yaml states the decision itself; every other profile does not.
  if [ "$name" = kind ]; then render "$name" "$@" || return 0; else render "$name" "${NOEXT[@]}" "$@" || return 0; fi
  if out="$(check "$name" "$w" "$s" "$d" "$i" 2>&1)"; then pass "$out"; else fail "$out"; fi
}

echo "== profiles =="
run default      0 0 0 0 --
run standalone   0 0 0 0 -- "${STANDALONE[@]}"
run auth-minimal 0 0 0 0 -- -f "$CHART/values-auth-minimal.yaml"
run staging      0 0 0 0 -- -f "$CHART/values-staging.yaml"
# values-kind.yaml is the shipped defaults minus the worker (S10): DeepWiki and
# Inventory beside the runtime plane (#1359 U5), so both provider pods are
# admitted on the platform listener and nothing on 8080.
SHIPPED_DEFAULTS=1 run kind 0 0 1 1 -- -f "$REPO/deploy/kind/values-kind.yaml"
echo "== composed installs =="
run worker       1 0 0 0 -- "${STANDALONE[@]}" "${WORKER[@]}"
run full         1 1 1 1 -- "${STANDALONE[@]}" "${WORKER[@]}" "${SUPERVISOR[@]}" "${DEEPWIKI[@]}" "${INVENTORY[@]}"
run deepwiki-only 0 0 1 0 -- "${STANDALONE[@]}" "${DEEPWIKI[@]}"
run inventory-only 0 0 0 1 -- "${STANDALONE[@]}" "${INVENTORY[@]}"
# The one gRPC port follows platformGrpc.port everywhere it appears.
EXPECT_GRPC=9555 run deepwiki-grpc-port 0 0 1 0 -- "${STANDALONE[@]}" "${DEEPWIKI[@]}" --set deepwiki.platformGrpc.port=9555
EXPECT_INV_GRPC=9555 run inventory-grpc-port 0 0 0 1 -- "${STANDALONE[@]}" "${INVENTORY[@]}" --set inventory.platformGrpc.port=9555

# Worker egress, mode proxy (#2951): the egress proxy and the named peers, no public rule.
EXPECT_WORKER_MODE=proxy run worker-proxy 1 0 0 0 -- "${STANDALONE[@]}" "${WORKER[@]}" \
  -f "$REPO/deploy/helm/tests/fixtures/egress-proxy-values.yaml" --set egressProxy.audit.enabled=false --set worker.networkPolicy.mode=proxy
# PgBouncer on: its ingress policy, and the pooler as a database peer.
PGBOUNCER=(--set pgbouncer.enabled=true --set-string pgbouncer.postgresHost=postgres.example.invalid
  --set-string pgbouncer.database=elitea --set-string pgbouncer.credentialsSecretName=elitea-pgbouncer)
run pgbouncer 1 0 0 0 -- "${STANDALONE[@]}" "${WORKER[@]}" "${PGBOUNCER[@]}"

# ── 1b. Worker egress values (#2951) ─────────────────────────────────────────
echo "== worker egress values =="
cat > "$WORK/private-values.yaml" <<'YAML'
worker:
  networkPolicy:
    privateEgress:
      - cidr: 10.30.0.0/16
        ports:
          - protocol: TCP
            port: 8443
main:
  env:
    ELITEA_WORKER_EGRESS_PRIVATE_PERMIT: "jira.corp.example,db:5432,10.40.0.0/24,10.50.0.7:5000,[fd00::7]:9000,fd00::8"
networkPolicies:
  metricsFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: monitoring
YAML
if render private "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" -f "$WORK/private-values.yaml"; then
  if out="$(python3 - "$WORK/private.yaml" <<'PY' 2>&1
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
pols = {d["metadata"]["name"]: d for d in docs if d["kind"] == "NetworkPolicy"}
eg = pols["elitea-worker-netpol"]["spec"]["egress"]
want = {"to": [{"ipBlock": {"cidr": "10.30.0.0/16"}}], "ports": [{"protocol": "TCP", "port": 8443}]}
assert want in eg, "privateEgress entry not rendered verbatim: " + str(eg)
# The permit CIDR and IP entries are admitted; the host name is not a block.
assert {"to": [{"ipBlock": {"cidr": "10.40.0.0/24"}}]} in eg, "permit CIDR missing"
assert {"to": [{"ipBlock": {"cidr": "10.50.0.7/32"}}], "ports": [{"protocol": "TCP", "port": 5000}]} in eg, "permit IP:port missing"
assert {"to": [{"ipBlock": {"cidr": "fd00::7/128"}}], "ports": [{"protocol": "TCP", "port": 9000}]} in eg, "permit [v6]:port missing"
assert {"to": [{"ipBlock": {"cidr": "fd00::8/128"}}]} in eg, "permit bare v6 missing"
# A short host name of hex letters with a port is a host, never an IPv6 block.
assert not any("db:" in str(r) for r in eg), "permit host db:5432 read as an address: " + str(eg)
mon = [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "monitoring"}}}]
for name, port in (("elitea-scheduler-netpol", 8081), ("elitea-llm-gateway-netpol", 8083)):
    rules = [r for r in pols[name]["spec"]["ingress"] if [p["port"] for p in r["ports"]] == [port]]
    assert len(rules) == 1 and rules[0]["from"] == mon, f"{name}: metricsFrom not admitted on {port} alone: {rules}"
print("privateEgress verbatim; permit CIDR, IP:port and [v6]:port admitted; metricsFrom reaches the scheduler and gateway health ports")
PY
)"; then pass "$out"; else fail "worker egress values: $out"; fi
fi
# allowPublicEgress false on both: no public rule, and no clusterCIDRs needed.
if render nopublic "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set networkPolicies.clusterCIDRs=null \
    --set worker.networkPolicy.allowPublicEgress=false --set llmGateway.networkPolicy.allowPublicEgress=false; then
  if python3 - "$WORK/nopublic.yaml" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
for d in docs:
    if d["kind"] == "NetworkPolicy":
        for r in d["spec"].get("egress", []):
            assert not any(p.get("ipBlock", {}).get("cidr") in ("0.0.0.0/0", "::/0") for p in r.get("to", [])), d["metadata"]["name"]
PY
  then pass "allowPublicEgress=false renders no public rule and needs no clusterCIDRs"
  else fail "allowPublicEgress=false still renders a public rule"; fi
fi
# A NATS of your own (nats.enabled=false): its namespace on natsClient.port, or egressPeers.nats.
for variant in namespace peers; do
  case "$variant" in
    namespace) args=(--set natsClient.namespace=messaging --set natsClient.port=4223);;
    peers) args=(--set natsClient.namespace=messaging --set 'networkPolicies.egressPeers.nats.to[0].podSelector.matchLabels.app=nats');;
  esac
  if render "nats-byo-$variant" "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set nats.enabled=false \
      --set natsBootstrap.enabled=false --set natsClient.tls.issuerRef.kind=ClusterIssuer "${args[@]}"; then
    if python3 - "$WORK/nats-byo-$variant.yaml" "$variant" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
want = {"namespace": {"to": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "messaging"}}}], "ports": [{"protocol": "TCP", "port": 4223}]},
        "peers": {"to": [{"podSelector": {"matchLabels": {"app": "nats"}}}], "ports": [{"protocol": "TCP", "port": 4222}]}}[sys.argv[2]]
for name in ("elitea-worker-netpol", "elitea-llm-gateway-egress"):
    eg = next(d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == name)["spec"]["egress"]
    assert want in eg, f"{name}: no rule {want}: {eg}"
    assert not any("app.kubernetes.io/component" in str(r) and "nats" in str(r) for r in eg), f"{name}: still names the bundled server"
PY
    then pass "a NATS of your own ($variant): the worker and the gateway reach it, and only it"
    else fail "a NATS of your own ($variant): wrong NATS rule"; fi
  fi
done
# egressEnabled=false with the statement: the worker policy is ingress-only again.
if render worker-egress-off "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" \
    --set worker.networkPolicy.egressEnabled=false --set worker.networkPolicy.externallyManaged=true; then
  if python3 -c '
import sys, yaml
p = next(d for d in yaml.safe_load_all(open(sys.argv[1])) if d and d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "elitea-worker-netpol")
assert p["spec"]["policyTypes"] == ["Ingress"] and "egress" not in p["spec"], p["spec"]' "$WORK/worker-egress-off.yaml"
  then pass "worker.networkPolicy.egressEnabled=false + externallyManaged renders the ingress-only policy"
  else fail "worker.networkPolicy.egressEnabled=false still restricts egress"; fi
fi

# ── 2. Guards ────────────────────────────────────────────────────────────────
echo "== guards =="
refuses() { # refuses <label> <message fragment> <helm args...>
  local label="$1" want="$2"; shift 2
  if helm template --api-versions cert-manager.io/v1 elitea "$CHART" "${NS[@]}" "${POSTURE[@]}" "$@" > /dev/null 2> "$WORK/refusal.err"; then
    fail "$label: rendered, but must be refused"
  elif grep -qF -- "$want" "$WORK/refusal.err"; then
    pass "$label: refused ($want)"
  else
    fail "$label: refused for another reason: $(tail -1 "$WORK/refusal.err")"
  fi
}
count_policies() { python3 -c '
import sys, yaml
print(sum(1 for d in yaml.safe_load_all(open(sys.argv[1])) if d and d["kind"] == "NetworkPolicy" and d["metadata"]["name"].endswith("-netpol")))' "$1"; }

refuses "allowPublicEgress with empty clusterCIDRs" "networkPolicies.clusterCIDRs: the cluster's pod and Service CIDRs" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set networkPolicies.clusterCIDRs=null
refuses "an egress policy without PostgreSQL" "networkPolicies.egressPeers.postgresql.to: where PostgreSQL is" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set networkPolicies.egressPeers.postgresql.to=null
refuses "worker egress off without the statement" "worker.networkPolicy.externallyManaged=true" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set worker.networkPolicy.egressEnabled=false
refuses "gateway egress off without the statement" "llmGateway.networkPolicy.externallyManaged=true" \
  "${STANDALONE[@]}" "${NOEXT[@]}" --set llmGateway.networkPolicy.enabled=false
refuses "mode proxy without the egress proxy" "egressProxy.enabled is false" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set worker.networkPolicy.mode=proxy
refuses "an unknown worker egress mode" "worker.networkPolicy.mode must be" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set worker.networkPolicy.mode=open
refuses "a link-local privateEgress block" "never the whole address space" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set 'worker.networkPolicy.privateEgress[0].cidr=169.254.169.254/32' \
  --set 'worker.networkPolicy.privateEgress[0].ports[0].port=80'
for wide in 0.0.0.0/0 128.0.0.0/1 160.0.0.0/4 169.0.0.0/8 127.0.0.0/8 ::/0 fe80::/10 ::1/128; do
  refuses "a privateEgress block of $wide" "never the whole address space" \
    "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set "worker.networkPolicy.privateEgress[0].cidr=$wide" \
    --set 'worker.networkPolicy.privateEgress[0].ports[0].port=443'
  refuses "a permit block of $wide" "which the worker's egress policy cannot admit" \
    "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set-string "main.env.ELITEA_WORKER_EGRESS_PRIVATE_PERMIT=$wide"
done
refuses "a permit address on the metadata range" "which the worker's egress policy cannot admit" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set-string 'main.env.ELITEA_WORKER_EGRESS_PRIVATE_PERMIT=169.254.169.254:80'
refuses "a privateEgress entry without ports" "has no ports" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set 'worker.networkPolicy.privateEgress[0].cidr=10.30.0.0/16'
refuses "a permit host name with nothing to admit it" "a host name cannot become a NetworkPolicy rule" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set-string main.env.ELITEA_WORKER_EGRESS_PRIVATE_PERMIT=jira.corp.example
refuses "empty worker publicEgressPorts" "worker.networkPolicy.publicEgressPorts is empty" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set worker.networkPolicy.publicEgressPorts=null

refuses "default values without the ingress decision" "explicit decision about who may reach elitea-main" \
  "${STANDALONE[@]}" --set networkPolicies.main.noExternalIngress=false
refuses "an unfilled placeholder peer" "unfilled placeholder" "${STANDALONE[@]}" \
  -f <(printf 'networkPolicies:\n  main:\n    extraIngressFrom:\n      - namespaceSelector:\n          matchLabels:\n            kubernetes.io/metadata.name: ""\n')
refuses "a values file that still turns platform-edge on" "worker.platformEdge was removed" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set worker.platformEdge.enabled=true
refuses "noExternalIngress with main.ingress.enabled (gateway-api)" "contradicts main.ingress.enabled" \
  "${STANDALONE[@]}" "${NOEXT[@]}" --set main.ingress.enabled=true --set networkPolicies.main.ingressFrom[0].podSelector.matchLabels.x=y --set main.ingress.gatewayApi=true \
  --set main.ingress.gateway.name=shared-gateway --set main.ingress.gateway.namespace=gateway-system
refuses "deepwiki without mutual TLS" "deepwiki.mtls.enabled is false, but the provider serves gRPC over mutual TLS only" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${DEEPWIKI[@]}" --set deepwiki.mtls.enabled=false
# The switch that once moved DeepWiki's artifact hop off 8080 (#1359 U5): the
# hop is always the platform listener now, so the key is refused, whatever
# its value, rather than read as "back to 8080".
refuses "deepwiki.callbackViaPlatformListener=false" "callbackViaPlatformListener was removed" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${DEEPWIKI[@]}" --set deepwiki.callbackViaPlatformListener=false
refuses "the retired DeepWiki HTTP callback origin" "ELITEA_DEEPWIKI_CALLBACK_BASE_URL was retired" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${DEEPWIKI[@]}" --set main.env.ELITEA_DEEPWIKI_CALLBACK_BASE_URL=http://elitea-main:8080
refuses "the retired Inventory HTTP callback origin" "ELITEA_INVENTORY_CALLBACK_BASE_URL was retired" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${INVENTORY[@]}" --set main.env.ELITEA_INVENTORY_CALLBACK_BASE_URL=http://elitea-main:8080
refuses "inventory without mutual TLS" "inventory.mtls.enabled is false, but the provider serves gRPC over mutual TLS only" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${INVENTORY[@]}" --set inventory.mtls.enabled=false
refuses "enabled=false without externallyManaged" "networkPolicies.externallyManaged" \
  "${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" --set networkPolicies.enabled=false
if render off-managed "${STANDALONE[@]}" "${WORKER[@]}" "${SUPERVISOR[@]}" --set networkPolicies.enabled=false --set networkPolicies.externallyManaged=true; then
  n="$(count_policies "$WORK/off-managed.yaml")"
  [ "$n" = "0" ] && pass "enabled=false + externallyManaged=true renders no chart-owned policies" || fail "enabled=false rendered $n policies"
fi

# A peer that is NOT in the chart: the gateway / ingress controller.
cat > "$WORK/peers.yaml" <<'YAML'
networkPolicies:
  main:
    ingressFrom:
      - namespaceSelector:
          matchLabels:
            kubernetes.io/metadata.name: gateway-system
        podSelector:
          matchLabels:
            gateway.example/name: edge
    extraIngressFrom:
      - ipBlock:
          cidr: 192.0.2.0/24
  probeFrom:
    - ipBlock:
        cidr: 198.51.100.0/24
YAML
# An ingress carries outside traffic, so these renders never inherit a
# profile's noExternalIngress=true.
GWAPI=(--set networkPolicies.main.noExternalIngress=false --set main.ingress.enabled=true --set main.ingress.gatewayApi=true
       --set main.ingress.gateway.name=shared-gateway --set main.ingress.gateway.namespace=gateway-system)
PLAIN=(--set networkPolicies.main.noExternalIngress=false --set main.ingress.enabled=true --set main.ingress.gatewayApi=false)
# extraIngressFrom satisfies the install-time decision, so what is refused here is
# the ingress-specific rule: the Ingress / HTTPRoute needs ingressFrom itself.
EXTRA=(--set 'networkPolicies.main.extraIngressFrom[0].ipBlock.cidr=192.0.2.0/24')
refuses "gateway-api ingress without ingressFrom" "main.ingress.enabled=true with networkPolicies.enabled=true needs networkPolicies.main.ingressFrom" "${STANDALONE[@]}" "${GWAPI[@]}" "${EXTRA[@]}"
refuses "plain ingress without ingressFrom"       "main.ingress.enabled=true with networkPolicies.enabled=true needs networkPolicies.main.ingressFrom" "${STANDALONE[@]}" "${PLAIN[@]}" "${EXTRA[@]}"
for variant in gwapi plain none; do
  case "$variant" in gwapi) args=("${GWAPI[@]}");; plain) args=("${PLAIN[@]}");; none) args=();; esac
  if render "ingress-$variant" "${STANDALONE[@]}" "${WORKER[@]}" "${SUPERVISOR[@]}" ${args[@]+"${args[@]}"} -f "$WORK/peers.yaml"; then
    if out="$(python3 - "$WORK/ingress-$variant.yaml" <<'PY' 2>&1
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
pols = {d["metadata"]["name"]: d for d in docs if d["kind"] == "NetworkPolicy"}
gw = {"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "gateway-system"}},
      "podSelector": {"matchLabels": {"gateway.example/name": "edge"}}}
extra = {"ipBlock": {"cidr": "192.0.2.0/24"}}
probe = {"ipBlock": {"cidr": "198.51.100.0/24"}}
http = next(r for r in pols["elitea-main-netpol"]["spec"]["ingress"] if [p["port"] for p in r["ports"]] == [8080])
assert gw in http["from"] and extra in http["from"] and probe in http["from"], http["from"]
rt = [r for r in pols["elitea-main-netpol"]["spec"]["ingress"] if r is not http]
assert rt and all(gw not in r["from"] and extra not in r["from"] for r in rt), "operator peers must not reach the runtime or platform listeners"
for n in ("elitea-sandbox-supervisor-netpol",):
    assert any(probe in r["from"] for r in pols[n]["spec"]["ingress"]), n + " lacks probeFrom"
for n in ("elitea-deepwiki-netpol", "elitea-inventory-netpol"):
    if n in pols:
        admin = [r for r in pols[n]["spec"]["ingress"] if [p["port"] for p in r["ports"]] == [9090]]
        assert len(admin) == 1 and admin[0]["from"] == [probe], n + ": the admin port must admit probeFrom only: " + str(admin)
print("peers present: 8080 admits gateway, extra and probe peers; runtime and platform listeners do not; supervisor admits probeFrom")
PY
)"; then pass "ingress ($variant) with ingressFrom: $out"; else fail "ingress ($variant) peers: $out"; fi
  fi
done

# ── monitoring.scraper (ADR-0058 E8.14) ──────────────────────────────────────
# The scraper peers reach every metrics port and nothing else: with the
# scraper peer removed, the render with monitoring.scraper set is the render
# without it, rule for rule (a rule whose only peer was the scraper is new);
# and each policy admits the scraper only on its component's metrics port.
echo "== monitoring.scraper =="
SCRAPE_BASE=("${STANDALONE[@]}" "${NOEXT[@]}" "${WORKER[@]}" "${SUPERVISOR[@]}" "${DEEPWIKI[@]}" "${INVENTORY[@]}"
  -f "$REPO/deploy/helm/tests/fixtures/egress-proxy-values.yaml" --set egressProxy.audit.enabled=false)
SCRAPER_PEER='[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"scrape-test"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus-scrape-test"}}}]'
if render scrape-off "${SCRAPE_BASE[@]}" && render scrape-on "${SCRAPE_BASE[@]}" --set-json "monitoring.scraper=$SCRAPER_PEER"; then
  if out="$(python3 - "$WORK/scrape-off.yaml" "$WORK/scrape-on.yaml" "$SCRAPER_PEER" <<'PY' 2>&1
import json, sys, yaml

off_path, on_path, peer_json = sys.argv[1:4]
peer = json.loads(peer_json)[0]

def load(path):
    return [d for d in yaml.safe_load_all(open(path)) if d]

def policies(docs):
    return {d["metadata"]["name"]: d for d in docs if d["kind"] == "NetworkPolicy"}

off_docs, on_docs = load(off_path), load(on_path)
off, on = policies(off_docs), policies(on_docs)
assert sorted(off) == sorted(on), f"the policy set changed: {sorted(set(off) ^ set(on))}"

# The container ports of the pods a policy selects, by name.
def pod_ports(docs, selector):
    ports = {}
    for d in docs:
        if d["kind"] not in ("Deployment", "StatefulSet"):
            continue
        labels = d["spec"]["template"]["metadata"].get("labels") or {}
        if all(labels.get(k) == v for k, v in selector.items()):
            # Native sidecars (the engines) are init containers.
            pod = d["spec"]["template"]["spec"]
            for c in (pod.get("initContainers") or []) + pod["containers"]:
                for p in c.get("ports") or []:
                    ports[p["name"]] = p["containerPort"]
    return ports

# The metrics port of each component, by container port name.
METRICS = {
    "elitea-worker-netpol": {"metrics"},
    "elitea-sandbox-supervisor-netpol": {"metrics"},
    "elitea-vector-netpol": {"health"},
    "elitea-scheduler-netpol": {"health"},
    "elitea-llm-gateway-netpol": {"http"},
    "elitea-deepwiki-netpol": {"admin", "engine-metrics"},
    "elitea-inventory-netpol": {"admin", "engine-metrics"},
    "elitea-main-netpol": {"audit-metrics"},
    "elitea-egress-proxy-netpol": {"admin"},
}
REQUIRED = ["elitea-worker-netpol", "elitea-sandbox-supervisor-netpol", "elitea-scheduler-netpol",
            "elitea-llm-gateway-netpol", "elitea-deepwiki-netpol", "elitea-inventory-netpol",
            "elitea-main-netpol", "elitea-egress-proxy-netpol"]

def rule_ports(rule):
    return tuple(sorted(str(p["port"]) for p in rule.get("ports") or []))

seen = {}
for name, pol in on.items():
    rules_on = pol["spec"].get("ingress") or []
    rules_off = off[name]["spec"].get("ingress") or []
    stripped = []
    for r in rules_on:
        frm = r.get("from") or []
        if peer in frm:
            assert frm[-1] == peer and frm.count(peer) == 1, f"{name}: the scraper is not appended once, last: {frm}"
            seen.setdefault(name, set()).update(rule_ports(r))
            rest = dict(r, **{"from": frm[:-1]})
            if rest["from"]:
                stripped.append(rest)
        else:
            stripped.append(r)
    assert stripped == rules_off, f"{name}: the scraper changed more than its own peer:\n on-minus-scraper={stripped}\n off={rules_off}"

for name in REQUIRED:
    assert name in seen, f"{name}: the scraper reaches no port of it"
nats = [n for n in on if n.endswith("-ingress") and "nats" in n]
for name, ports in seen.items():
    if name in nats:
        want = {"7777"}
    else:
        assert name in METRICS, f"{name}: the scraper reaches a policy with no metrics port: {sorted(ports)}"
        sel = on[name]["spec"]["podSelector"].get("matchLabels") or {}
        named = pod_ports(on_docs, sel)
        want = {str(named[n]) for n in METRICS[name] if n in named}
        if name == "elitea-main-netpol" and not want:
            want = {"9464"}  # main.auditExport.metrics.port: the rule exists without the port
    got = ports
    assert got <= want, f"{name}: the scraper reaches {sorted(got - want)}, which is not the metrics port {sorted(want)}"
print(f"the scraper is appended on the metrics ports of {len(seen)} policies and changes nothing else")
PY
)"; then pass "$out"; else fail "monitoring.scraper: $out"; fi
fi

echo
if [ "$failures" -ne 0 ]; then
  echo "$failures failure(s)" >&2
  exit 1
fi
echo "all NetworkPolicy checks passed"
