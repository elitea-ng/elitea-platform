#!/usr/bin/env bash
# render-nats-security.sh — the NATS security posture (#1076), asserted on the
# RENDERED output of the three parts of the elitea chart that have to agree
# about it:
#
#   nats (templates/nats/ + the upstream chart dependency)
#                               the server: NATS CA, server certificate,
#                               TLS + verify_and_map, the permission table,
#                               the ingress NetworkPolicy, its refusals
#   natsBootstrap               the bootstrap identity and its connection
#   natsClient                  one client certificate per component, the
#                               mounts and env that point at it, tls:// URLs,
#                               and the URL refusals
#
# The agreement is the point. Each part can be internally fine while the
# certificate a component presents names no user, is signed by an issuer the
# server does not trust, or comes from a pod the NetworkPolicy does not admit.
# Every one of those installs cleanly and then fails every connection.
#
# What this does NOT prove: that a grant in the permission table is the right
# one. libs/go/natsconn/natstest runs every service's real code against the
# rendered config for that (ci-go.yml, ci-gateway.yml).
#
# Run deploy/helm/elitea/build-deps.sh first (CI does). Needs helm and
# python3 + PyYAML.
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

DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
HELM="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

NS=elitea
EL=(elitea "$DIR/helm/elitea" -n "$NS"
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
# The server, the bootstrap and the platform are one render now; the files
# below keep their names so each section reads the render it always did.
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" > "$TMP/elitea.yaml"
cp "$TMP/elitea.yaml" "$TMP/nats-scale1.yaml"
cp "$TMP/elitea.yaml" "$TMP/bootstrap.yaml"
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" -f "$DIR/helm/elitea/values-nats-ha.yaml" > "$TMP/nats-ha.yaml"
# The same HA render on a cluster that serves approver-policy (#1076 F3).
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" -f "$DIR/helm/elitea/values-nats-ha.yaml" \
  --api-versions policy.cert-manager.io/v1alpha1/CertificateRequestPolicy > "$TMP/nats-ha-ap.yaml"
# The command-bus alerts (#1081 review G3): with the Prometheus Operator
# served, the rule renders together with the exporter whose series it reads.
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' > "$TMP/nats-base-prom.yaml"
# The sub-application hosts on (#1359): their cancellation fan-out identities.
# On the standalone profile's runtime plane: their engines make model calls
# over ModelService on elitea-main's platform listener (#1359 U2), so the
# chart refuses them without it. Their native engines keep their vectors in
# elitea-vector (ADR-0031), so vector is on too (3 replicas: render-vector.sh).
"$HELM" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n "$NS" -f "$DIR/helm/elitea/values-standalone.yaml" \
  --set deepwiki.enabled=true --set deepwiki.env.ELITEA_DEEPWIKI_GIT_ALLOWLIST=github.com \
  --set inventory.enabled=true --set inventory.env.ELITEA_INVENTORY_GIT_ALLOWLIST=github.com \
  --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.secretName=elitea-inventory-db --set inventory.secrets.ELITEA_INVENTORY_DATABASE_URL.key=url \
  --set vector.enabled=true --set qdrant.enabled=true \
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true > "$TMP/elitea-subapp.yaml"
# The standalone profile: the runtime plane on, so the command bus's
# identities (elitea-main-runtime, elitea-worker) render too.
"$HELM" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n "$NS" -f "$DIR/helm/elitea/values-standalone.yaml" --set worker.enabled=true --set main.runtime.indexIngestDispatch.enabled=false --set-string main.runtime.indexIngestDispatch.commandStream= \
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true > "$TMP/elitea-runtime.yaml"

# Schema validation of the NATS renders (R9), the server's and the
# bootstrap's resources in the full render.
# KUBECONFORM names the binary; CI sets NATS_REQUIRE_KUBECONFORM=1 so a missing
# binary fails instead of reading as a pass. The approver-policy schema is not
# in the pinned CRD catalog release, so it comes from the catalog commit that
# added it (pinned by SHA).
KUBECONFORM="${KUBECONFORM:-}"
# (Not ${CRD_SCHEMAS:-...}: the template's own braces would end the expansion.)
if [ -z "${CRD_SCHEMAS:-}" ]; then
  CRD_SCHEMAS='https://raw.githubusercontent.com/datreeio/CRDs-catalog/v0.0.12/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
fi
POLICY_SCHEMAS='https://raw.githubusercontent.com/datreeio/CRDs-catalog/b2fd9c93e43e444946da75401bfa0eac8eeb9a38/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
: > "$TMP/refusals"
if [ -n "$KUBECONFORM" ]; then
  if "$KUBECONFORM" -strict -summary -kubernetes-version 1.30.0 \
      -schema-location default -schema-location "$CRD_SCHEMAS" -schema-location "$POLICY_SCHEMAS" \
      "$TMP/nats-scale1.yaml" "$TMP/nats-ha.yaml" "$TMP/nats-ha-ap.yaml" > "$TMP/kubeconform.out" 2>&1; then
    echo "ok	kubeconform: the scale-1, HA and HA + approver-policy renders (server and bootstrap) are schema-valid" >> "$TMP/refusals"
  else
    echo "KUBECONFORM-FAILED	kubeconform on the NATS renders	$(tr '\n' ' ' < "$TMP/kubeconform.out")" >> "$TMP/refusals"
  fi
elif [ "${NATS_REQUIRE_KUBECONFORM:-0}" = "1" ]; then
  echo "KUBECONFORM-MISSING	kubeconform on the NATS renders	NATS_REQUIRE_KUBECONFORM=1 and KUBECONFORM is unset" >> "$TMP/refusals"
else
  echo "kubeconform: skipped (set KUBECONFORM to a kubeconform binary to validate the NATS renders)" >&2
fi

# Refusals: each render below MUST fail, with the reason named.
refuse() {
  local name="$1" want="$2"; shift 2
  if "$HELM" template --api-versions cert-manager.io/v1 "$@" > /dev/null 2> "$TMP/refusal.err"; then
    echo "REFUSAL-NOT-RAISED	$name" >> "$TMP/refusals"
  elif grep -qF -- "$want" "$TMP/refusal.err"; then
    echo "ok	$name" >> "$TMP/refusals"
  else
    echo "WRONG-REASON	$name	$(tail -1 "$TMP/refusal.err")" >> "$TMP/refusals"
  fi
}
NA=("${EL[@]}")
refuse "nats: verify_and_map off"             "verify_and_map must be true"  "${NA[@]}" --set nats.config.nats.tls.merge.verify_and_map=false
refuse "nats: TLS off"                        "tls.enabled is false"         "${NA[@]}" --set nats.config.nats.tls.enabled=false
refuse "nats: no_auth_user"                   "no_auth_user"                 "${NA[@]}" --set nats.config.merge.no_auth_user=anyone
refuse "nats: allow_non_tls"                  "allow_non_tls"                "${NA[@]}" --set nats.config.merge.allow_non_tls=true
refuse "nats: users in the global account"    "authorization is set"         "${NA[@]}" --set 'nats.config.merge.authorization.users[0].user=spiffe://elitea.internal/nats/elitea-main'
refuse "nats: a plane's account removed"      "exactly MAIN, GATEWAY, SCHEDULER, RUNTIME, WORKER and SUBAPP" "${NA[@]}" --set nats.config.merge.accounts.RUNTIME=null
refuse "nats: the scheduler's account removed" "exactly MAIN, GATEWAY, SCHEDULER, RUNTIME, WORKER and SUBAPP" "${NA[@]}" --set nats.config.merge.accounts.SCHEDULER=null
refuse "nats: the sub-app hosts' account removed" "exactly MAIN, GATEWAY, SCHEDULER, RUNTIME, WORKER and SUBAPP" "${NA[@]}" --set nats.config.merge.accounts.SUBAPP=null
refuse "nats: SUBAPP gets JetStream"          "holds NO streams"             "${NA[@]}" --set nats.config.merge.accounts.SUBAPP.jetstream=enabled
refuse "nats: SUBAPP exports"                 "account SUBAPP exports"       "${NA[@]}" --set 'nats.config.merge.accounts.SUBAPP.exports[0].stream=elitea.>'
refuse "nats: the worker's account removed"   "exactly MAIN, GATEWAY, SCHEDULER, RUNTIME, WORKER and SUBAPP" "${NA[@]}" --set nats.config.merge.accounts.WORKER=null
refuse "nats: an extra account"               "exactly MAIN, GATEWAY, SCHEDULER, RUNTIME, WORKER and SUBAPP" "${NA[@]}" --set nats.config.merge.accounts.EXTRA.jetstream=enabled
refuse "nats: WORKER JetStream unbounded"     "max_streams: 1"               "${NA[@]}" --set nats.config.merge.accounts.WORKER.jetstream=enabled
refuse "nats: WORKER JetStream widened"       "max_streams: 1"               "${NA[@]}" --set nats.config.merge.accounts.WORKER.jetstream.max_streams=5
refuse "nats: WORKER exports"                 "account WORKER exports"       "${NA[@]}" --set 'nats.config.merge.accounts.WORKER.exports[0].stream=elitea.>'
refuse "nats: GATEWAY export widened"         "is neither the soft-alert stream" "${NA[@]}" --set 'nats.config.merge.accounts.GATEWAY.exports[0].stream=gateway.>' --set 'nats.config.merge.accounts.GATEWAY.exports[0].accounts[0]=MAIN'
refuse "nats: SCHEDULER gets JetStream"       "holds NO streams"             "${NA[@]}" --set nats.config.merge.accounts.SCHEDULER.jetstream=enabled
refuse "nats: SCHEDULER exports"              "account SCHEDULER exports"    "${NA[@]}" --set 'nats.config.merge.accounts.SCHEDULER.exports[0].stream=elitea.>'
refuse "nats: MAIN export widened"            "is not the credential change stream" "${NA[@]}" --set 'nats.config.merge.accounts.MAIN.exports[0].stream=elitea.>'
refuse "nats: RUNTIME imports"                "account RUNTIME imports"      "${NA[@]}" --set 'nats.config.merge.accounts.RUNTIME.imports[0].stream.account=GATEWAY' --set 'nats.config.merge.accounts.RUNTIME.imports[0].stream.subject=gateway.events.project.*.events'
# Mutations of one user's grants: a values file derived from values.yaml, so
# the rest of the table stays as shipped.
mutate() {
  local out="$1" expr="$2"
  python3 - "$DIR/helm/elitea/values.yaml" "$out" "$expr" <<'PYM'
import sys, yaml
v = yaml.safe_load(open(sys.argv[1]))
accts = v["nats"]["config"]["merge"]["accounts"]
def user(acct, ident):
    return next(u for u in accts[acct]["users"] if u["user"].endswith("/nats/" + ident))
exec(sys.argv[3])
yaml.safe_dump({"nats": {"config": {"merge": {"accounts": accts}}}}, open(sys.argv[2], "w"))
PYM
}
mutate "$TMP/m-bootstrap-purge.yaml" 'user("GATEWAY","elitea-nats-bootstrap-gateway")["permissions"]["publish"]["allow"].append("$JS.API.STREAM.PURGE.GATEWAY_BUDGET")'
refuse "nats: a bootstrap may purge"          "Nobody deletes or purges"     "${NA[@]}" -f "$TMP/m-bootstrap-purge.yaml"
mutate "$TMP/m-gw-create.yaml" 'user("GATEWAY","elitea-llm-gateway")["permissions"]["publish"]["allow"].append("$JS.API.STREAM.CREATE.GATEWAY_BUDGET")'
refuse "nats: a service may create a stream"  "Only the account's bootstrap" "${NA[@]}" -f "$TMP/m-gw-create.yaml"
mutate "$TMP/m-sched-consumer.yaml" 'user("SCHEDULER","elitea-scheduler")["permissions"]["publish"]["allow"].append("$JS.API.CONSUMER.CREATE.GATEWAY_BUDGET_DELTAS.budget-writeback.>")'
refuse "nats: the scheduler may create its consumer" "only the account's bootstrap creates consumers" "${NA[@]}" -f "$TMP/m-sched-consumer.yaml"
# The scheduler's way into GATEWAY is exactly three service subjects on its
# one consumer, imported under its JetStream API prefix (#1076 reply-subject fix).
mutate "$TMP/m-sched-back.yaml" 'accts["GATEWAY"]["users"].append(dict(user("SCHEDULER","elitea-scheduler"))); accts["SCHEDULER"]["users"] = [u for u in accts["SCHEDULER"]["users"] if not u["user"].endswith("/elitea-scheduler")]'
refuse "nats: the scheduler back in GATEWAY"  "The scheduler belongs in SCHEDULER"   "${NA[@]}" -f "$TMP/m-sched-back.yaml"
mutate "$TMP/m-svc-any-consumer.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if "MSG.NEXT" in e.get("service",""))["service"] = "$JS.API.CONSUMER.MSG.NEXT.GATEWAY_BUDGET_DELTAS.*"'
refuse "nats: pull export widened to any consumer" "budget-writeback services" "${NA[@]}" -f "$TMP/m-svc-any-consumer.yaml"
mutate "$TMP/m-svc-to-main.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if "MSG.NEXT" in e.get("service",""))["accounts"] = ["SCHEDULER", "MAIN"]'
refuse "nats: pull export to another account" "budget-writeback services"   "${NA[@]}" -f "$TMP/m-svc-to-main.yaml"
mutate "$TMP/m-svc-api.yaml" 'accts["GATEWAY"]["exports"].append({"service": "$JS.API.CONSUMER.CREATE.GATEWAY_BUDGET_DELTAS.budget-writeback.>", "accounts": ["SCHEDULER"]})'
refuse "nats: a consumer-create service export" "budget-writeback services"  "${NA[@]}" -f "$TMP/m-svc-api.yaml"
mutate "$TMP/m-svc-rt.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if "MSG.NEXT" in e.get("service","")).pop("response_type")'
refuse "nats: pull export loses response_type stream" "budget-writeback services" "${NA[@]}" -f "$TMP/m-svc-rt.yaml"
mutate "$TMP/m-imp-to.yaml" 'next(i for i in accts["SCHEDULER"]["imports"] if "MSG.NEXT" in i["service"]["subject"])["to"] = "$JS.API.CONSUMER.MSG.NEXT.GATEWAY_BUDGET_DELTAS.budget-writeback"'
refuse "nats: SCHEDULER import off the API prefix" "SCHEDULER import"        "${NA[@]}" -f "$TMP/m-imp-to.yaml"
# The credential change flow (#3515): MAIN exports its one subject to GATEWAY
# only, GATEWAY imports exactly that, unmapped, and no GATEWAY user publishes
# elitea-main's family.
mutate "$TMP/m-cred-extra-export.yaml" 'accts["MAIN"]["exports"].append({"stream": "elitea.events.project.*.presence", "accounts": ["GATEWAY"]})'
refuse "nats: a second MAIN export"             "is not the credential change stream" "${NA[@]}" -f "$TMP/m-cred-extra-export.yaml"
mutate "$TMP/m-cred-export-to.yaml" 'accts["MAIN"]["exports"][0]["accounts"] = ["GATEWAY", "SCHEDULER"]'
refuse "nats: MAIN export to another account"   "is not the credential change stream" "${NA[@]}" -f "$TMP/m-cred-export-to.yaml"
mutate "$TMP/m-cred-import-subj.yaml" 'accts["GATEWAY"]["imports"][0]["stream"]["subject"] = "elitea.>"'
refuse "nats: GATEWAY import widened"           "is not MAIN's exported credential change stream" "${NA[@]}" -f "$TMP/m-cred-import-subj.yaml"
mutate "$TMP/m-cred-import-to.yaml" 'accts["GATEWAY"]["imports"][0]["to"] = "gateway.credentials.changed"'
refuse "nats: GATEWAY import mapped"            "is not MAIN's exported credential change stream" "${NA[@]}" -f "$TMP/m-cred-import-to.yaml"
mutate "$TMP/m-cred-no-import.yaml" 'accts["GATEWAY"]["imports"] = None'
refuse "nats: MAIN export nobody imports"       "Both or neither"              "${NA[@]}" -f "$TMP/m-cred-no-import.yaml"
mutate "$TMP/m-cred-gw-pub.yaml" 'user("GATEWAY","elitea-llm-gateway")["permissions"]["publish"]["allow"].append("elitea.credentials.v1.changed")'
refuse "nats: the gateway may publish a credential change" "never writes elitea-main's family" "${NA[@]}" -f "$TMP/m-cred-gw-pub.yaml"
mutate "$TMP/m-cred-sched-import.yaml" 'accts["SCHEDULER"]["imports"].append({"stream": {"account": "MAIN", "subject": "elitea.credentials.v1.changed"}})'
refuse "nats: SCHEDULER imports the credential changes" "SCHEDULER import"     "${NA[@]}" -f "$TMP/m-cred-sched-import.yaml"
mutate "$TMP/m-imp-other.yaml" 'accts["SCHEDULER"]["imports"].append({"service": {"account": "GATEWAY", "subject": "gateway.budget.delta"}})'
refuse "nats: SCHEDULER imports another subject" "SCHEDULER import"          "${NA[@]}" -f "$TMP/m-imp-other.yaml"
# The security-signal drain (ADR-0058 E1.2, #2343): elitea-main's way into
# GATEWAY is exactly three service subjects on security-signal-ingest,
# imported under its JetStream API prefix; nobody but the bootstrap creates a
# consumer on the stream.
SIG="GATEWAY_SECURITY_SIGNALS.security-signal-ingest"
mutate "$TMP/m-sig-any-consumer.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if e.get("service","").startswith("$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS"))["service"] = "$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS.*"'
refuse "nats: signal pull export widened to any consumer" "security-signal-ingest services" "${NA[@]}" -f "$TMP/m-sig-any-consumer.yaml"
mutate "$TMP/m-sig-to-sched.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if e.get("service","").startswith("$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS"))["accounts"] = ["MAIN", "SCHEDULER"]'
refuse "nats: signal pull export to another account" "security-signal-ingest services" "${NA[@]}" -f "$TMP/m-sig-to-sched.yaml"
mutate "$TMP/m-sig-create-export.yaml" 'accts["GATEWAY"]["exports"].append({"service": "$JS.API.CONSUMER.CREATE.'"$SIG"'.>", "accounts": ["MAIN"]})'
refuse "nats: a signal consumer-create service export" "security-signal-ingest services" "${NA[@]}" -f "$TMP/m-sig-create-export.yaml"
mutate "$TMP/m-sig-main-create.yaml" 'user("MAIN","elitea-main")["permissions"]["publish"]["allow"].append("$JS.API.CONSUMER.CREATE.'"$SIG"'.>")'
refuse "nats: elitea-main may create the signal consumer" "only the account's bootstrap creates consumers" "${NA[@]}" -f "$TMP/m-sig-main-create.yaml"
mutate "$TMP/m-sig-gw-create.yaml" 'user("GATEWAY","elitea-llm-gateway")["permissions"]["publish"]["allow"].append("$JS.API.CONSUMER.CREATE.'"$SIG"'.>")'
refuse "nats: the gateway may create the signal consumer" "only the account's bootstrap creates consumers" "${NA[@]}" -f "$TMP/m-sig-gw-create.yaml"
mutate "$TMP/m-sig-imp-to.yaml" 'next(i for i in accts["MAIN"]["imports"] if "MSG.NEXT" in i.get("service",{}).get("subject",""))["to"] = "$JS.API.CONSUMER.MSG.NEXT.'"$SIG"'"'
refuse "nats: MAIN signal import off the API prefix" "MAIN import"            "${NA[@]}" -f "$TMP/m-sig-imp-to.yaml"
mutate "$TMP/m-sig-imp-subject.yaml" 'accts["MAIN"]["imports"].append({"service": {"account": "GATEWAY", "subject": "gateway.security.signal.v1.*"}})'
refuse "nats: MAIN imports the signal subject"     "MAIN import"            "${NA[@]}" -f "$TMP/m-sig-imp-subject.yaml"
mutate "$TMP/m-sig-imp-wb.yaml" 'accts["MAIN"]["imports"].append({"service": {"account": "GATEWAY", "subject": "$JS.API.CONSUMER.INFO.GATEWAY_BUDGET_DELTAS.budget-writeback"}, "to": "JS.GATEWAY.API.CONSUMER.INFO.GATEWAY_BUDGET_DELTAS.budget-writeback"})'
refuse "nats: MAIN imports the scheduler's consumer" "MAIN import"          "${NA[@]}" -f "$TMP/m-sig-imp-wb.yaml"
# The volume stream's drain (ADR-0058 E1.20a, #2569): the same three service
# subjects on security-signal-volume-ingest, to MAIN only. An export the
# guard does not list fails the render until the guard is updated with it.
VOL="GATEWAY_SECURITY_SIGNALS_VOLUME.security-signal-volume-ingest"
mutate "$TMP/m-vol-any-consumer.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if e.get("service","").startswith("$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS_VOLUME"))["service"] = "$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS_VOLUME.*"'
refuse "nats: volume pull export widened to any consumer" "security-signal-volume-ingest services" "${NA[@]}" -f "$TMP/m-vol-any-consumer.yaml"
mutate "$TMP/m-vol-to-sched.yaml" 'next(e for e in accts["GATEWAY"]["exports"] if e.get("service","").startswith("$JS.API.CONSUMER.MSG.NEXT.GATEWAY_SECURITY_SIGNALS_VOLUME"))["accounts"] = ["MAIN", "SCHEDULER"]'
refuse "nats: volume pull export to another account" "security-signal-volume-ingest services" "${NA[@]}" -f "$TMP/m-vol-to-sched.yaml"
mutate "$TMP/m-vol-new-export.yaml" 'accts["GATEWAY"]["exports"].append({"stream": "gateway.security.volume.v1.*", "accounts": ["MAIN"]})'
refuse "nats: an unlisted export of the volume subject" "GATEWAY export"   "${NA[@]}" -f "$TMP/m-vol-new-export.yaml"
mutate "$TMP/m-vol-create-export.yaml" 'accts["GATEWAY"]["exports"].append({"service": "$JS.API.CONSUMER.CREATE.'"$VOL"'.>", "accounts": ["MAIN"]})'
refuse "nats: a volume consumer-create service export" "security-signal-volume-ingest services" "${NA[@]}" -f "$TMP/m-vol-create-export.yaml"
mutate "$TMP/m-vol-main-create.yaml" 'user("MAIN","elitea-main")["permissions"]["publish"]["allow"].append("$JS.API.CONSUMER.CREATE.'"$VOL"'.>")'
refuse "nats: elitea-main may create the volume consumer" "only the account's bootstrap creates consumers" "${NA[@]}" -f "$TMP/m-vol-main-create.yaml"
mutate "$TMP/m-vol-gw-create.yaml" 'user("GATEWAY","elitea-llm-gateway")["permissions"]["publish"]["allow"].append("$JS.API.CONSUMER.CREATE.'"$VOL"'.>")'
refuse "nats: the gateway may create the volume consumer" "only the account's bootstrap creates consumers" "${NA[@]}" -f "$TMP/m-vol-gw-create.yaml"
mutate "$TMP/m-vol-imp-subject.yaml" 'accts["MAIN"]["imports"].append({"service": {"account": "GATEWAY", "subject": "gateway.security.volume.v1.*"}})'
refuse "nats: MAIN imports the volume subject"     "MAIN import"            "${NA[@]}" -f "$TMP/m-vol-imp-subject.yaml"
mutate "$TMP/m-vol-imp-to.yaml" 'next(i for i in accts["MAIN"]["imports"] if "MSG.NEXT.GATEWAY_SECURITY_SIGNALS_VOLUME" in i.get("service",{}).get("subject",""))["to"] = "$JS.API.CONSUMER.MSG.NEXT.'"$VOL"'"'
refuse "nats: MAIN volume import off the API prefix" "MAIN import"          "${NA[@]}" -f "$TMP/m-vol-imp-to.yaml"
# The worker's way into RUNTIME (#1081 review S1): nine service subjects on its
# three durables, imported under its JetStream API prefix.
mutate "$TMP/m-worker-back.yaml" 'accts["RUNTIME"]["users"].append(dict(user("WORKER","elitea-worker"))); accts["WORKER"]["users"] = [u for u in accts["WORKER"]["users"] if not u["user"].endswith("/elitea-worker")]'
refuse "nats: the worker back in RUNTIME"     "The worker belongs in WORKER"  "${NA[@]}" -f "$TMP/m-worker-back.yaml"
mutate "$TMP/m-worker-extra.yaml" 'accts["WORKER"]["users"].append({"user": "spiffe://elitea.internal/nats/elitea-other"})'
refuse "nats: another user in WORKER"         "holds elitea-worker and its bootstrap only" "${NA[@]}" -f "$TMP/m-worker-extra.yaml"
mutate "$TMP/m-rt-any-consumer.yaml" 'next(e for e in accts["RUNTIME"]["exports"] if "MSG.NEXT.ELITEA_RT_V1_AGENT" in e.get("service",""))["service"] = "$JS.API.CONSUMER.MSG.NEXT.ELITEA_RT_V1_AGENT.*"'
refuse "nats: RUNTIME pull export widened"    "worker-durable services"      "${NA[@]}" -f "$TMP/m-rt-any-consumer.yaml"
mutate "$TMP/m-rt-to-main.yaml" 'next(e for e in accts["RUNTIME"]["exports"] if "MSG.NEXT" in e.get("service",""))["accounts"] = ["WORKER", "MAIN"]'
refuse "nats: RUNTIME export to another account" "worker-durable services"   "${NA[@]}" -f "$TMP/m-rt-to-main.yaml"
mutate "$TMP/m-rt-stream-info.yaml" 'accts["RUNTIME"]["exports"].append({"service": "$JS.API.STREAM.INFO.ELITEA_RT_V1_AGENT", "accounts": ["WORKER"]})'
refuse "nats: RUNTIME exports stream info"    "worker-durable services"      "${NA[@]}" -f "$TMP/m-rt-stream-info.yaml"
mutate "$TMP/m-rt-rt.yaml" 'next(e for e in accts["RUNTIME"]["exports"] if "MSG.NEXT" in e.get("service","")).pop("response_type")'
refuse "nats: RUNTIME pull export loses response_type stream" "worker-durable services" "${NA[@]}" -f "$TMP/m-rt-rt.yaml"
mutate "$TMP/m-rt-missing.yaml" 'accts["RUNTIME"]["exports"] = [e for e in accts["RUNTIME"]["exports"] if "INDEX" not in e["service"]]; accts["WORKER"]["imports"] = [i for i in accts["WORKER"]["imports"] if "INDEX" not in i["service"]["subject"]]'
refuse "nats: a worker durable not exported"  "worker-durable services"      "${NA[@]}" -f "$TMP/m-rt-missing.yaml"
mutate "$TMP/m-wimp-to.yaml" 'next(i for i in accts["WORKER"]["imports"] if "MSG.NEXT" in i["service"]["subject"])["to"] = "$JS.API.CONSUMER.MSG.NEXT.ELITEA_RT_V1_VALIDATE.elitea-configuration-worker-v1"'
refuse "nats: WORKER import off the API prefix" "WORKER import"              "${NA[@]}" -f "$TMP/m-wimp-to.yaml"
mutate "$TMP/m-wimp-other.yaml" 'accts["WORKER"]["imports"].append({"service": {"account": "RUNTIME", "subject": "elitea.rt.v1.agent.d.*"}})'
refuse "nats: WORKER imports a command subject" "WORKER import"             "${NA[@]}" -f "$TMP/m-wimp-other.yaml"
mutate "$TMP/m-main-consumer.yaml" 'user("MAIN","elitea-main")["permissions"]["publish"]["allow"].append("$JS.API.CONSUMER.CREATE.KV_OTHER.>")'
refuse "nats: main may create a consumer off its bucket" "only the account's bootstrap creates consumers" "${NA[@]}" -f "$TMP/m-main-consumer.yaml"
# The sub-application hosts (#1359): each its own application's cancel
# subjects and inbox, nothing else, and only these two users in SUBAPP.
mutate "$TMP/m-subapp-wide.yaml" 'user("SUBAPP","elitea-deepwiki")["permissions"]["publish"]["allow"].append("elitea.subapp.inventory.cancel.*")'
refuse "nats: DeepWiki may cancel Inventory's runs" "nothing else"           "${NA[@]}" -f "$TMP/m-subapp-wide.yaml"
mutate "$TMP/m-subapp-sub.yaml" 'user("SUBAPP","elitea-inventory")["permissions"]["subscribe"]["allow"].append("elitea.subapp.>")'
refuse "nats: Inventory may watch every app's cancels" "nothing else"       "${NA[@]}" -f "$TMP/m-subapp-sub.yaml"
mutate "$TMP/m-subapp-extra.yaml" 'accts["SUBAPP"]["users"].append({"user": "spiffe://elitea.internal/nats/elitea-other"})'
refuse "nats: another user in SUBAPP"         "holds elitea-deepwiki and elitea-inventory only" "${NA[@]}" -f "$TMP/m-subapp-extra.yaml"
mutate "$TMP/m-subapp-moved.yaml" 'accts["MAIN"]["users"].append(dict(user("SUBAPP","elitea-deepwiki"))); accts["SUBAPP"]["users"] = [u for u in accts["SUBAPP"]["users"] if not u["user"].endswith("/elitea-deepwiki")]'
refuse "nats: a sub-app host outside SUBAPP"  "A sub-application host belongs in SUBAPP" "${NA[@]}" -f "$TMP/m-subapp-moved.yaml"
mutate "$TMP/m-dup.yaml" 'accts["RUNTIME"]["users"].append(dict(user("MAIN","elitea-main")))'
refuse "nats: one identity in two accounts"   "is declared in accounts"      "${NA[@]}" -f "$TMP/m-dup.yaml"
mutate "$TMP/m-wrong-bootstrap.yaml" 'accts["MAIN"]["users"].append({"user": "spiffe://elitea.internal/nats/elitea-nats-bootstrap-extra"})'
refuse "nats: another plane's bootstrap"      "is a bootstrap identity in account MAIN" "${NA[@]}" -f "$TMP/m-wrong-bootstrap.yaml"
mutate "$TMP/m-password.yaml" 'user("MAIN","elitea-main")["password"] = "x"'
refuse "nats: a password user"                "carries a password"           "${NA[@]}" -f "$TMP/m-password.yaml"
refuse "nats: NetworkPolicy off, unstated"    "nats.networkPolicy.enabled is false" "${NA[@]}" --set nats.networkPolicy.enabled=false
refuse "nats: alerts with the exporter off"   "nats.promExporter.enabled is false" "${NA[@]}" --set nats.promExporter.enabled=false
HA=("${EL[@]}" -f "$DIR/helm/elitea/values-nats-ha.yaml")
refuse "nats: HA routes trust the client CA"   "must be /etc/nats-certs/cluster/ca.crt" "${HA[@]}" --set nats.config.cluster.tls.merge.ca_file=/etc/nats-ca-cert/ca.crt
refuse "nats: HA routes reuse the client cert" "ROUTE certificate's own Secret" "${HA[@]}" --set nats.config.cluster.tls.secretName=elitea-nats-server-tls
refuse "nats: HA routes do not verify"         "verify must be true"          "${HA[@]}" --set nats.config.cluster.tls.merge.verify=false
refuse "nats: HA route issuer = client issuer" "same issuer as nats.security.issuerRef" "${HA[@]}" --set nats.security.ca.create=false --set nats.security.issuerRef.name=nats-ca --set nats.security.routeIssuerRef.name=nats-ca --set natsClient.tls.issuerRef.name=nats-ca --set natsClient.tls.issuerRef.kind=ClusterIssuer
refuse "nats: approver-policy required, not served" "does not serve policy.cert-manager.io" "${NA[@]}" --set nats.security.approverPolicy.enabled=true
refuse "nats: HA routes in plaintext"         "cluster.tls.enabled false"    "${HA[@]}" --set nats.config.cluster.tls.enabled=false
refuse "bootstrap: nats:// URL"               "is not tls://"                "${EL[@]}" --set natsBootstrap.natsUrl=nats://elitea-nats:4222
refuse "bootstrap: credential URL"            "user information"             "${EL[@]}" --set natsBootstrap.natsUrl=tls://u:p@elitea-nats:4222
refuse "bootstrap: connectWait eats the deadline" "leaves the Job under a minute" "${EL[@]}" --set natsBootstrap.connectWait=590
refuse "bootstrap: an account left out"       "must be [main, gateway, runtime, worker]" "${EL[@]}" --set 'natsBootstrap.accounts={main,gateway,runtime}'
# A numeric value that is not an integer must fail the render: `int64` would
# turn it into 0, which natscli reads as the server default (MaxAckPending
# 1000, MaxBytes unbounded). Review of #1296.
refuse "bootstrap: maxAckPending with a unit"  "deltas.writeback.maxAckPending must be an integer" "${EL[@]}" --set natsBootstrap.deltas.writeback.maxAckPending=40k
refuse "bootstrap: maxBytes with a unit"       "deltas.maxBytes must be an integer" "${EL[@]}" --set natsBootstrap.deltas.maxBytes=1GiB
printf 'natsBootstrap:\n  deltas:\n    maxMsgs: 1.5\n' > "$TMP/fractional.yaml"   # a YAML float, not a --set string
refuse "bootstrap: a fractional maxMsgs (YAML float)" "deltas.maxMsgs must be a whole number" "${EL[@]}" -f "$TMP/fractional.yaml"
refuse "bootstrap: a fractional maxMsgs (--set)" "deltas.maxMsgs must be an integer" "${EL[@]}" --set natsBootstrap.deltas.maxMsgs=1.5
refuse "bootstrap: a runtime maxMsgs typo"     "runtime.agent.maxMsgs must be an integer" "${EL[@]}" --set natsBootstrap.runtime.agent.maxMsgs=1o24
# The scheduler's write-back rule: never without a scrape path.
refuse "elitea: a non-integer maxAckPending in the rule" "scheduler.metrics.prometheusRule.maxAckPending must be a whole number" "${EL[@]}" --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' --set scheduler.metrics.prometheusRule.maxAckPending=40k
# With the Prometheus Operator served, a rendered budget-writeback rule ALWAYS
# comes with a scrape path (the PodMonitor, or the scrape annotations): a rule
# over a metric nothing scrapes is an alert that cannot fire.
monitoring_case() {
  local name="$1" want_rule="$2" want_scrape="$3"; shift 3
  local out
  if ! out="$("$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --api-versions monitoring.coreos.com/v1 --set-json 'monitoring.scraper=[{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}}]' "$@" 2>&1)"; then
    echo "RENDER-FAILED	$name	$(echo "$out" | tail -1)" >> "$TMP/refusals"; return
  fi
  local rule=no scrape=no
  # Here-strings, not `echo | grep -q`: under pipefail, grep -q closing the
  # pipe early makes echo fail with SIGPIPE on a large render, and the match
  # then reads as a miss.
  grep -q "name: elitea-scheduler-budget-writeback" <<<"$out" && rule=yes
  { grep -q "^kind: PodMonitor" <<<"$out" || grep -q "prometheus.io/scrape: \"true\"" <<<"$out"; } && scrape=yes
  if [ "$rule" = "$want_rule" ] && [ "$scrape" = "$want_scrape" ]; then
    echo "ok	$name" >> "$TMP/refusals"
  else
    echo "WRONG-MONITORING	$name	rule=$rule scrape=$scrape, want rule=$want_rule scrape=$want_scrape" >> "$TMP/refusals"
  fi
}
monitoring_case "elitea: Operator defaults scrape and alert together" yes yes
# Since S11 the gateway (and DeepWiki/Inventory when on) ship their own
# PodMonitor under the Operator; switch them off so "scrape=no" measures the
# scheduler's scrape path alone.
OTHER_MONITORS=(--set llmGateway.metrics.podMonitor.enabled=false
                --set deepwiki.metrics.podMonitor.enabled=false
                --set inventory.metrics.podMonitor.enabled=false
                --set main.safetyAlerts.podMonitor.enabled=false)
# monitoring.enabled=false also keeps out the PodMonitors of the worker,
# elitea-vector and the NATS exporter (ADR-0058 E8.14).
monitoring_case "elitea: no scrape path, no rule" no no --set scheduler.metrics.podMonitor.enabled=false "${OTHER_MONITORS[@]}" --set monitoring.enabled=false
monitoring_case "elitea: annotations alone carry the rule" yes yes --set scheduler.metrics.podMonitor.enabled=false --set scheduler.metrics.scrapeAnnotations=true
refuse "elitea: plaintext unacknowledged"     "allowPlaintext"               "${EL[@]}" --set nats.enabled=false --set natsClient.tls.enabled=false
refuse "elitea: plaintext with the bundled server" "plaintext is only for a NATS you run yourself" "${EL[@]}" --set natsClient.tls.enabled=false --set natsClient.tls.allowPlaintext=true
refuse "elitea: clients dial another server than the bundled one" "Point natsClient at the bundled server" "${EL[@]}" --set natsClient.service=other-nats
refuse "bootstrap: plaintext NATS of your own"  "has no plaintext mode"      "${EL[@]}" --set nats.enabled=false --set natsClient.tls.enabled=false --set natsClient.tls.allowPlaintext=true
refuse "elitea: the old client keys under nats" "moved to natsClient"        "${EL[@]}" --set nats.tls.enabled=true
refuse "elitea: nats:// gateway URL"          "not tls://"                   "${EL[@]}" --set-string llmGateway.env.GATEWAY_NATS_URL=nats://elitea-nats:4222
refuse "elitea: nats:// main URL"             "not tls://"                   "${EL[@]}" --set-string main.env.ELITEA_EVENTS_NATS_URL=nats://elitea-nats:4222
refuse "elitea: credential in a scheduler URL" "user information"            "${EL[@]}" --set-string scheduler.env.GATEWAY_NATS_URL=tls://u:p@elitea-nats:4222
refuse "elitea: NATS in another namespace, namespaced Issuer" "is a namespaced Issuer" "${EL[@]}" --set nats.enabled=false --set natsClient.namespace=nats-elsewhere
refuse "elitea: renamed NATS client, policy not updated" "would be dropped at the NATS port" "${EL[@]}" --set scheduler.nameOverride=sched
refuse "elitea: tls:// with TLS off"          "tls:// but natsClient.tls.enabled is false" "${EL[@]}" --set nats.enabled=false --set natsBootstrap.enabled=false --set natsClient.tls.enabled=false --set natsClient.tls.allowPlaintext=true --set-string llmGateway.env.GATEWAY_NATS_URL=tls://elitea-nats:4222
# A renamed client renders once the operator states the policy matches.
if "$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set scheduler.nameOverride=sched --set natsClient.networkPolicyClientNamesManaged=true > /dev/null 2> "$TMP/rn.err"; then
  echo "ok	elitea: a renamed client with the policy managed renders" >> "$TMP/refusals"
else
  echo "REFUSED-A-VALID-TOPOLOGY	elitea: renamed client, managed	$(tail -1 "$TMP/rn.err")" >> "$TMP/refusals"
fi
# NATS in another namespace renders with a ClusterIssuer.
if "$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set nats.enabled=false --set natsClient.namespace=nats-elsewhere --set natsClient.tls.issuerRef.kind=ClusterIssuer --set natsClient.tls.issuerRef.name=nats-ca > /dev/null 2> "$TMP/ci.err"; then
  echo "ok	elitea: NATS elsewhere with a ClusterIssuer renders" >> "$TMP/refusals"
else
  echo "REFUSED-A-VALID-TOPOLOGY	elitea: NATS elsewhere with a ClusterIssuer	$(tail -1 "$TMP/ci.err")" >> "$TMP/refusals"
fi
# And the one acknowledged way out renders.
if "$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set nats.enabled=false --set natsBootstrap.enabled=false --set natsClient.tls.enabled=false --set natsClient.tls.allowPlaintext=true > "$TMP/plain.yaml" 2> "$TMP/plain.err"; then
  echo "ok	elitea: acknowledged plaintext renders" >> "$TMP/refusals"
else
  echo "REFUSED-THE-ESCAPE-HATCH	elitea: acknowledged plaintext	$(tail -1 "$TMP/plain.err")" >> "$TMP/refusals"
fi
# The issuer deletes only Secrets the chart's own Certificates write (#1370).
# With certificate.create=false the Secrets are yours, and nothing renders
# that could delete them.
if "$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set natsBootstrap.tls.certificate.create=false \
    --set natsBootstrap.tls.secretNames.main=m --set natsBootstrap.tls.secretNames.gateway=g \
    --set natsBootstrap.tls.secretNames.runtime=r --set natsBootstrap.tls.secretNames.worker=w > "$TMP/own-certs.yaml" 2> "$TMP/own-certs.err"; then
  if grep -q "nats-bootstrap-issuer" "$TMP/own-certs.yaml"; then
    echo "DELETES-YOUR-SECRETS	bootstrap: certificate.create=false renders the issuer" >> "$TMP/refusals"
  else
    echo "ok	bootstrap: certificate.create=false renders no issuer" >> "$TMP/refusals"
  fi
else
  echo "REFUSED-A-VALID-TOPOLOGY	bootstrap: your own certificate Secrets	$(tail -1 "$TMP/own-certs.err")" >> "$TMP/refusals"
fi
# The Job's issuer (#2911): Secrets it would delete and overwrite, a mount it
# cannot make, and waits that leave no time to reconcile are refused.
refuse "bootstrap: secretNames with certificate.create" "would delete those Secrets" "${EL[@]}" --set natsBootstrap.tls.secretNames.main=shared
refuse "bootstrap: mountPath /"                         "absolute directory other than /" "${EL[@]}" --set natsBootstrap.tls.mountPath=/
refuse "bootstrap: issueWait + connectWait past the deadline" "issueWait" "${EL[@]}" --set natsBootstrap.tls.certificate.issueWait=300
refuse "bootstrap: issueWait not an integer"            "must be an integer" "${EL[@]}" --set natsBootstrap.tls.certificate.issueWait=2m
refuse "bootstrap: admissionPolicy true without the API" "does not serve admissionregistration.k8s.io/v1" "${EL[@]}" --set natsBootstrap.tls.certificate.admissionPolicy=true
refuse "bootstrap: admissionPolicy not a mode"          "set true, false or" "${EL[@]}" --set natsBootstrap.tls.certificate.admissionPolicy=yes
# The bootstrap Job's egress policy (natsBootstrap.networkPolicy): opt-in, and
# refused where it would cut the issue init container off from the API server
# or the bootstrap off from a NATS the chart cannot see.
refuse "bootstrap: egress policy without API server addresses" "apiServer.cidrs is empty" "${EL[@]}" --set natsBootstrap.networkPolicy.enabled=true
refuse "bootstrap: egress policy without API server ports" "apiServer.ports is empty" "${EL[@]}" --set natsBootstrap.networkPolicy.enabled=true \
  --set 'natsBootstrap.networkPolicy.apiServer.cidrs={10.0.0.2/32}' --set 'natsBootstrap.networkPolicy.apiServer.ports=null'
refuse "bootstrap: egress policy, own NATS, no rule for it" "Add a rule for it to natsBootstrap.networkPolicy.extraEgress" "${EL[@]}" --set nats.enabled=false \
  --set natsBootstrap.networkPolicy.enabled=true --set 'natsBootstrap.networkPolicy.apiServer.cidrs={10.0.0.2/32}'
refuse "bootstrap: egress policy, natsUrl elsewhere, no rule for it" "Add a rule for it to natsBootstrap.networkPolicy.extraEgress" "${EL[@]}" \
  --set natsBootstrap.natsUrl=tls://nats.example.invalid:4222 \
  --set natsBootstrap.networkPolicy.enabled=true --set 'natsBootstrap.networkPolicy.apiServer.cidrs={10.0.0.2/32}'
refuse "bootstrap: egress policy, an address without a prefix" "is not a CIDR" "${EL[@]}" --set natsBootstrap.networkPolicy.enabled=true \
  --set 'natsBootstrap.networkPolicy.apiServer.cidrs={10.0.0.2}'
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set natsBootstrap.networkPolicy.enabled=true \
  --set 'natsBootstrap.networkPolicy.apiServer.cidrs={10.0.0.2/32}' --set natsBootstrap.natsUrl=tls://nats.example.invalid:4222 \
  --set 'natsBootstrap.networkPolicy.extraEgress[0].ports[0].port=4222' \
  --set 'natsBootstrap.networkPolicy.dnsEgress[0].ports[0].port=5353' > "$TMP/bootstrap-egress-own.yaml"
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set natsBootstrap.networkPolicy.enabled=true \
  --set 'natsBootstrap.networkPolicy.apiServer.cidrs={10.0.0.2/32,10.0.0.3/32}' > "$TMP/bootstrap-egress.yaml"
# The admission policy that pins what the issuer may create: opt-in.
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set natsBootstrap.tls.certificate.admissionPolicy=auto \
  --api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy > "$TMP/issuer-policy.yaml"
"$HELM" template --api-versions cert-manager.io/v1 "${EL[@]}" --set natsBootstrap.tls.certificate.admissionPolicy=auto > "$TMP/issuer-policy-unserved.yaml"

python3 - "$TMP" "$NS" "$DIR/argocd/applications" <<'PY'
import json, pathlib, re, sys, yaml

tmp, ns, apps = pathlib.Path(sys.argv[1]), sys.argv[2], pathlib.Path(sys.argv[3])
results = []

def check(name, cond, detail=""):
    results.append((name, bool(cond), detail))

def docs(f):
    return [d for d in yaml.safe_load_all(open(tmp / f)) if d]

def conf_json(text):
    # The upstream chart renders JSON with unquoted `<< >>` values and
    # include directives; quote the one variable so json can read the rest.
    text = re.sub(r':\s*\$SERVER_NAME', ': "$SERVER_NAME"', text)
    text = re.sub(r':\s*(\d+)(Gi|Mi|Ki)\b', r': "\1\2"', text)
    return json.loads(text)

IDS = {
    "MAIN": ["elitea-main", "elitea-nats-bootstrap-main"],
    "GATEWAY": ["elitea-llm-gateway", "elitea-nats-bootstrap-gateway"],
    "SCHEDULER": ["elitea-scheduler"],
    "RUNTIME": ["elitea-main-runtime", "elitea-nats-bootstrap-runtime"],
    "WORKER": ["elitea-worker", "elitea-nats-bootstrap-worker"],
    "SUBAPP": ["elitea-deepwiki", "elitea-inventory"],
}
ALL = [i for ids in IDS.values() for i in ids]
URI = lambda i: f"spiffe://elitea.internal/nats/{i}"
ALERTS = "gateway.events.project.*.events"

# ── the server ────────────────────────────────────────────────────────────
# The server's and the bootstrap's objects out of the full render: what the
# separate nats and nats-bootstrap charts rendered before they were bundled.
def natsdocs(f):
    return [d for d in docs(f) if d["metadata"]["name"].startswith(("elitea-nats", "nats-bootstrap"))
            or (d["metadata"].get("labels") or {}).get("app.kubernetes.io/name") in ("nats", "nats-bootstrap")]
scale1, ha = natsdocs("nats-scale1.yaml"), natsdocs("nats-ha.yaml")
base = natsdocs("nats-base-prom.yaml")
rules = [x for x in base if x["kind"] == "PrometheusRule"]
exporter = [c for x in base if x["kind"] == "StatefulSet" for c in x["spec"]["template"]["spec"]["containers"] if c["name"] == "prom-exporter"]
check("the alert rule renders with the exporter it reads (jsz series, nats_ prefix)", bool(rules) and bool(exporter) and "-jsz=all" in exporter[0].get("args", []) and "-prefix=nats" in exporter[0].get("args", []), exporter[0].get("args") if exporter else None)
dl = [r for x in rules for g in x["spec"]["groups"] for r in g["rules"] if r.get("alert") == "EliteaRuntimeCommandDeadLettered"]
check("the dead-letter alert fires on NEW records (last_seq increase), not on delete markers left until the TTL",
      dl and "increase(nats_stream_last_seq" in dl[0]["expr"] and "KV_ELITEA_RT_V1_DEADLETTER" in dl[0]["expr"] and "total_messages" not in dl[0]["expr"], dl)
def nats_conf(d):
    cm = [x for x in d if x["kind"] == "ConfigMap" and "nats.conf" in x.get("data", {})]
    return conf_json(cm[0]["data"]["nats.conf"])
c1, c3 = nats_conf(scale1), nats_conf(ha)

for label, c in (("scale-1", c1), ("HA", c3)):
    tls = c.get("tls", {})
    check(f"{label}: client port TLS with verify_and_map and the NATS CA", tls.get("verify_and_map") is True and tls.get("ca_file", "").endswith("ca.crt") and tls.get("cert_file"))
    check(f"{label}: no no_auth_user, no allow_non_tls, no users in the global account", not any(k in c for k in ("no_auth_user", "allow_non_tls", "authorization")))
    check(f"{label}: http monitor stays on 8222 (exporter over localhost, kubelet probes)", c.get("http_port") == 8222)
check("both profiles carry the SAME accounts and permission table", c1["accounts"] == c3["accounts"])
accts = c1["accounts"]
check("one account per plane: exactly MAIN, GATEWAY, SCHEDULER, RUNTIME, WORKER and SUBAPP", set(accts) == set(IDS), sorted(accts))
users = {}
for acct, a in accts.items():
    if acct in ("SCHEDULER", "SUBAPP"):
        check(f"{acct}: no JetStream (it holds no stream a reply subject could land in)", a.get("jetstream") in (None, "disabled"), a.get("jetstream"))
    elif acct == "WORKER":
        check("WORKER: JetStream bounded to one stream (its dead-letter bucket)", isinstance(a.get("jetstream"), dict) and a["jetstream"].get("max_streams") == 1, a.get("jetstream"))
    else:
        check(f"{acct}: JetStream enabled in the account", a.get("jetstream") == "enabled")
    names = [u["user"] for u in a.get("users", [])]
    check(f"{acct}: declares exactly its plane's identities", set(names) == {URI(i) for i in IDS.get(acct, [])}, sorted(names))
    for u in a.get("users", []):
        users[u["user"]] = u.get("permissions", {})
check("every identity is declared once", len(users) == len(ALL))
for i in ALL:
    sub = users.get(URI(i), {}).get("subscribe", {}).get("allow", [])
    check(f"{i} subscribes to its own inbox prefix", f"_INBOX_{i}.>" in sub, sub)
    others = [s for s in sub if s.startswith("_INBOX")  and s != f"_INBOX_{i}.>"]
    check(f"{i} subscribes to no other inbox", not others, others)
for app, other in (("deepwiki", "inventory"), ("inventory", "deepwiki")):
    perms = users.get(URI(f"elitea-{app}"), {})
    own = f"elitea.subapp.{app}.cancel.*"
    check(f"elitea-{app} publishes exactly its own cancel subjects", perms.get("publish", {}).get("allow") == [own], perms.get("publish"))
    check(f"elitea-{app} subscribes its own cancel subjects and inbox only",
          sorted(perms.get("subscribe", {}).get("allow", [])) == sorted([own, f"_INBOX_elitea-{app}.>"]), perms.get("subscribe"))
check("SUBAPP exports and imports nothing", not accts.get("SUBAPP", {}).get("exports") and not accts.get("SUBAPP", {}).get("imports"))
destroy = re.compile(r"^\$JS\.API\.(STREAM\.(DELETE|PURGE|MSG\.DELETE)|ACCOUNT\.PURGE)")
admin = re.compile(r"^\$JS\.API\.STREAM\.(CREATE|UPDATE)")
for i in ALL:
    pub = users.get(URI(i), {}).get("publish", {}).get("allow", [])
    check(f"{i} may not delete or purge a stream", not [p for p in pub if destroy.match(p) or p in (">", "$JS.API.>")])
    consumers = [p for p in pub if re.match(r"^\$JS\.API\.CONSUMER\.(DURABLE\.)?CREATE", p)]
    if i.startswith("elitea-nats-bootstrap-"):
        pass
    elif i == "elitea-main":
        check("elitea-main creates consumers only on its own presence bucket (the watcher)", all(p.startswith("$JS.API.CONSUMER.CREATE.KV_ELITEA_CANVAS_PRESENCE.") for p in consumers), consumers)
    else:
        check(f"{i} may not create a consumer", not consumers, consumers)
    made = [p for p in pub if admin.match(p)]
    if i.startswith("elitea-nats-bootstrap-"):
        check(f"{i} may create and update streams", made, pub)
    else:
        check(f"{i} may not create or update a stream", not made, made)
WB = "GATEWAY_BUDGET_DELTAS.budget-writeback"
SIG = "GATEWAY_SECURITY_SIGNALS.security-signal-ingest"
VOL = "GATEWAY_SECURITY_SIGNALS_VOLUME.security-signal-volume-ingest"
check("GATEWAY exports exactly the soft-alert stream to MAIN, the budget-writeback services to SCHEDULER and the security-signal-ingest services to MAIN",
      accts["GATEWAY"].get("exports") == [
          {"stream": ALERTS, "accounts": ["MAIN"]},
          {"service": f"$JS.API.CONSUMER.INFO.{WB}", "accounts": ["SCHEDULER"]},
          {"service": f"$JS.API.CONSUMER.MSG.NEXT.{WB}", "response_type": "stream", "accounts": ["SCHEDULER"]},
          {"service": f"$JS.ACK.{WB}.>", "accounts": ["SCHEDULER"]},
          {"service": f"$JS.API.CONSUMER.INFO.{SIG}", "accounts": ["MAIN"]},
          {"service": f"$JS.API.CONSUMER.MSG.NEXT.{SIG}", "response_type": "stream", "accounts": ["MAIN"]},
          {"service": f"$JS.ACK.{SIG}.>", "accounts": ["MAIN"]},
          {"service": f"$JS.API.CONSUMER.INFO.{VOL}", "accounts": ["MAIN"]},
          {"service": f"$JS.API.CONSUMER.MSG.NEXT.{VOL}", "response_type": "stream", "accounts": ["MAIN"]},
          {"service": f"$JS.ACK.{VOL}.>", "accounts": ["MAIN"]},
      ], accts["GATEWAY"].get("exports"))
check("SCHEDULER imports exactly those services, the API under the scheduler's prefix JS.GATEWAY.API",
      accts["SCHEDULER"].get("imports") == [
          {"service": {"account": "GATEWAY", "subject": f"$JS.API.CONSUMER.INFO.{WB}"}, "to": f"JS.GATEWAY.API.CONSUMER.INFO.{WB}"},
          {"service": {"account": "GATEWAY", "subject": f"$JS.API.CONSUMER.MSG.NEXT.{WB}"}, "to": f"JS.GATEWAY.API.CONSUMER.MSG.NEXT.{WB}"},
          {"service": {"account": "GATEWAY", "subject": f"$JS.ACK.{WB}.>"}},
      ], accts["SCHEDULER"].get("imports"))
schedp = users.get(URI("elitea-scheduler"), {}).get("publish", {}).get("allow", [])
check("elitea-scheduler publishes only its three imported subjects",
      sorted(schedp) == sorted([f"JS.GATEWAY.API.CONSUMER.INFO.{WB}", f"JS.GATEWAY.API.CONSUMER.MSG.NEXT.{WB}", f"$JS.ACK.{WB}.>"]), schedp)
check("SCHEDULER exports nothing", not accts["SCHEDULER"].get("exports"))
CRED = "elitea.credentials.v1.changed"
check("MAIN exports exactly its credential change stream to GATEWAY (#3515)",
      accts["MAIN"].get("exports") == [{"stream": CRED, "accounts": ["GATEWAY"]}], accts["MAIN"].get("exports"))
check("GATEWAY imports exactly MAIN's credential change stream, unmapped (#3515)",
      accts["GATEWAY"].get("imports") == [{"stream": {"account": "MAIN", "subject": CRED}}], accts["GATEWAY"].get("imports"))
check("MAIN imports exactly GATEWAY's soft-alert stream and the security-signal-ingest services, the API under elitea-main's prefix JS.GATEWAY.API",
      accts["MAIN"].get("imports") == [
          {"stream": {"account": "GATEWAY", "subject": ALERTS}},
          {"service": {"account": "GATEWAY", "subject": f"$JS.API.CONSUMER.INFO.{SIG}"}, "to": f"JS.GATEWAY.API.CONSUMER.INFO.{SIG}"},
          {"service": {"account": "GATEWAY", "subject": f"$JS.API.CONSUMER.MSG.NEXT.{SIG}"}, "to": f"JS.GATEWAY.API.CONSUMER.MSG.NEXT.{SIG}"},
          {"service": {"account": "GATEWAY", "subject": f"$JS.ACK.{SIG}.>"}},
          {"service": {"account": "GATEWAY", "subject": f"$JS.API.CONSUMER.INFO.{VOL}"}, "to": f"JS.GATEWAY.API.CONSUMER.INFO.{VOL}"},
          {"service": {"account": "GATEWAY", "subject": f"$JS.API.CONSUMER.MSG.NEXT.{VOL}"}, "to": f"JS.GATEWAY.API.CONSUMER.MSG.NEXT.{VOL}"},
          {"service": {"account": "GATEWAY", "subject": f"$JS.ACK.{VOL}.>"}},
      ], accts["MAIN"].get("imports"))
mainp = users.get(URI("elitea-main"), {})
check("elitea-main publishes presence on its own family, never the gateway's",
      "elitea.events.project.*.presence" in mainp.get("publish", {}).get("allow", [])
      and "elitea.events.project.*.workspace" in mainp.get("publish", {}).get("allow", [])
      and "elitea.events.project.*.conversations" in mainp.get("publish", {}).get("allow", [])
      and "elitea.events.project.*.provider_tokens" in mainp.get("publish", {}).get("allow", [])
      and not any(p.startswith("gateway.") for p in mainp.get("publish", {}).get("allow", []))
      and "gateway.>" in mainp.get("publish", {}).get("deny", []), mainp.get("publish"))
check("elitea-main publishes the credential change subject and does not read it (#3515)",
      CRED in mainp.get("publish", {}).get("allow", []) and CRED not in mainp.get("subscribe", {}).get("allow", []), mainp)
check("the gateway reads the credential change subject and may not publish it (#3515)",
      CRED in users.get(URI("elitea-llm-gateway"), {}).get("subscribe", {}).get("allow", [])
      and CRED not in users.get(URI("elitea-llm-gateway"), {}).get("publish", {}).get("allow", []))
check("only the gateway reads the credential change subject (#3515)",
      [i for i in ALL if CRED in users.get(URI(i), {}).get("subscribe", {}).get("allow", [])] == ["elitea-llm-gateway"])
check("elitea-main reads exactly the five families the SSE route forwards and the signal feed",
      sorted(mainp.get("subscribe", {}).get("allow", [])) == sorted(["elitea.events.project.*.presence", "elitea.events.project.*.workspace", "elitea.events.project.*.conversations", "elitea.events.project.*.provider_tokens", ALERTS, "elitea.events.security.signals", "_INBOX_elitea-main.>"]), mainp.get("subscribe"))
check("elitea-main publishes and reads the security signal live feed; no other identity reads or publishes it (E5.12)",
      "elitea.events.security.signals" in mainp.get("publish", {}).get("allow", [])
      and [i for i in ALL if any(p.startswith("elitea.events.security") or p in ("elitea.events.>", "elitea.>", ">")
                                 for p in users.get(URI(i), {}).get("subscribe", {}).get("allow", [])
                                 + users.get(URI(i), {}).get("publish", {}).get("allow", []))] == ["elitea-main"], mainp)
gwp = users.get(URI("elitea-llm-gateway"), {}).get("publish", {}).get("allow", [])
check("the gateway cannot publish on elitea-main's presence family", not any(p.startswith("elitea.") for p in gwp), gwp)
mainpub = mainp.get("publish", {}).get("allow", [])
check("elitea-main reaches GATEWAY through exactly the three security-signal-ingest subjects",
      sorted(p for p in mainpub if p.startswith("JS.GATEWAY.") or p.startswith("$JS.ACK.GATEWAY")) ==
      sorted([f"JS.GATEWAY.API.CONSUMER.INFO.{SIG}", f"JS.GATEWAY.API.CONSUMER.MSG.NEXT.{SIG}", f"$JS.ACK.{SIG}.>",
              f"JS.GATEWAY.API.CONSUMER.INFO.{VOL}", f"JS.GATEWAY.API.CONSUMER.MSG.NEXT.{VOL}", f"$JS.ACK.{VOL}.>"]), mainpub)
check("elitea-main may publish on neither security-signal subject",
      not any(p.startswith("gateway.security.") or p in ("gateway.>", ">") for p in mainpub), mainpub)
check("the gateway publishes the volume subjects and reads the volume stream's info (ADR-0058 E1.20a)",
      "gateway.security.volume.v1.*" in gwp and "$JS.API.STREAM.INFO.GATEWAY_SECURITY_SIGNALS_VOLUME" in gwp, gwp)
check("the gateway publishes the v1 security-signal subjects and reads the signal stream's info",
      "gateway.security.signal.v1.*" in gwp and "$JS.API.STREAM.INFO.GATEWAY_SECURITY_SIGNALS" in gwp, gwp)
check("the gateway may not touch any consumer ($JS.API.CONSUMER.> denied)",
      "$JS.API.CONSUMER.>" in users.get(URI("elitea-llm-gateway"), {}).get("publish", {}).get("deny", [])
      and not any(p.startswith("$JS.API.CONSUMER.") or p.startswith("$JS.ACK.") for p in gwp), gwp)
bgwp = users.get(URI("elitea-nats-bootstrap-gateway"), {}).get("publish", {}).get("allow", [])
check("the GATEWAY bootstrap creates the signal stream and exactly its one consumer",
      all(p in bgwp for p in ("$JS.API.STREAM.CREATE.GATEWAY_SECURITY_SIGNALS", "$JS.API.STREAM.UPDATE.GATEWAY_SECURITY_SIGNALS",
                             f"$JS.API.CONSUMER.CREATE.{SIG}.>", f"$JS.API.CONSUMER.INFO.{SIG}"))
      and not any(p.startswith("$JS.API.CONSUMER.CREATE.GATEWAY_SECURITY_SIGNALS.") and not p.startswith(f"$JS.API.CONSUMER.CREATE.{SIG}.") for p in bgwp), bgwp)
check("the GATEWAY bootstrap creates the volume stream and exactly its one consumer",
      all(p in bgwp for p in ("$JS.API.STREAM.CREATE.GATEWAY_SECURITY_SIGNALS_VOLUME", "$JS.API.STREAM.UPDATE.GATEWAY_SECURITY_SIGNALS_VOLUME",
                             f"$JS.API.CONSUMER.CREATE.{VOL}.>", f"$JS.API.CONSUMER.INFO.{VOL}"))
      and not any(p.startswith("$JS.API.CONSUMER.CREATE.GATEWAY_SECURITY_SIGNALS_VOLUME.") and not p.startswith(f"$JS.API.CONSUMER.CREATE.{VOL}.") for p in bgwp), bgwp)
RT_DURABLES = (("ELITEA_RT_V1_VALIDATE", "elitea-configuration-worker-v1"), ("ELITEA_RT_V1_AGENT", "elitea-agent-worker-v1"), ("ELITEA_RT_V1_INDEX", "elitea-index-worker-v1"))
# The governed durables (ADR-0039, #1115) follow the legacy three.
RT_DURABLES += tuple((st, du.replace("-worker-v1", "-worker-governed-v1")) for st, du in RT_DURABLES)
want_rt_exports = []
want_w_imports = []
for st, du in RT_DURABLES:
    want_rt_exports += [
        {"service": f"$JS.API.CONSUMER.INFO.{st}.{du}", "accounts": ["WORKER"]},
        {"service": f"$JS.API.CONSUMER.MSG.NEXT.{st}.{du}", "response_type": "stream", "accounts": ["WORKER"]},
        {"service": f"$JS.ACK.{st}.{du}.>", "accounts": ["WORKER"]},
    ]
    want_w_imports += [
        {"service": {"account": "RUNTIME", "subject": f"$JS.API.CONSUMER.INFO.{st}.{du}"}, "to": f"JS.RUNTIME.API.CONSUMER.INFO.{st}.{du}"},
        {"service": {"account": "RUNTIME", "subject": f"$JS.API.CONSUMER.MSG.NEXT.{st}.{du}"}, "to": f"JS.RUNTIME.API.CONSUMER.MSG.NEXT.{st}.{du}"},
        {"service": {"account": "RUNTIME", "subject": f"$JS.ACK.{st}.{du}.>"}},
    ]
check("RUNTIME exports exactly its six worker durables' INFO, MSG.NEXT and ACK services to WORKER, and imports nothing",
      accts["RUNTIME"].get("exports") == want_rt_exports and not accts["RUNTIME"].get("imports"), accts["RUNTIME"].get("exports"))
check("WORKER imports exactly those services, the API under the workers' prefix JS.RUNTIME.API, and exports nothing",
      accts["WORKER"].get("imports") == want_w_imports and not accts["WORKER"].get("exports"), accts["WORKER"].get("imports"))
# The runtime command bus (docs/runtime-command-bus.md): the producer publishes
# commands and cannot consume them; the worker consumes and cannot publish one.
rt_main = users.get(URI("elitea-main-runtime"), {}).get("publish", {})
rt_worker = users.get(URI("elitea-worker"), {}).get("publish", {})
check("elitea-main-runtime publishes the three command routes, legacy and governed, and the replay wake-up",
      {"elitea.rt.v1.validate.d.*", "elitea.rt.v1.agent.d.*", "elitea.rt.v1.index.d.*",
       "elitea.rt.v1.validate.g.*", "elitea.rt.v1.agent.g.*", "elitea.rt.v1.index.g.*", "elitea.rt.v1.replay.wake"} <= set(rt_main.get("allow", [])), rt_main.get("allow"))
check("elitea-main-runtime subscribes the replay wake-up (its replicas carry it)",
      "elitea.rt.v1.replay.wake" in users.get(URI("elitea-main-runtime"), {}).get("subscribe", {}).get("allow", []))
check("elitea-main-runtime publishes and subscribes the governed-credential invalidation fan-out (#1121)",
      "elitea.rt.v1.security.invalidation" in rt_main.get("allow", []) and
      "elitea.rt.v1.security.invalidation" in users.get(URI("elitea-main-runtime"), {}).get("subscribe", {}).get("allow", []))
check("elitea-main-runtime publishes and subscribes the kill switch's suspension fan-out (#1493)",
      "elitea.rt.v1.safety.suspension" in rt_main.get("allow", []) and
      "elitea.rt.v1.safety.suspension" in users.get(URI("elitea-main-runtime"), {}).get("subscribe", {}).get("allow", []))
check("elitea-main-runtime may not pull or ack a command",
      not [p for p in rt_main.get("allow", []) if p.startswith(("$JS.ACK", "$JS.API.CONSUMER.MSG.NEXT"))] and "$JS.ACK.>" in rt_main.get("deny", []))
check("elitea-worker may not publish a command or the wake-up (denied, not merely unlisted)",
      "elitea.rt.v1.>" in rt_worker.get("deny", []) and not [p for p in rt_worker.get("allow", []) if p.startswith("elitea.rt.")])
check("elitea-worker publishes exactly its imported durable subjects and its dead-letter bucket's",
      sorted(rt_worker.get("allow", [])) == sorted(
          [f"JS.RUNTIME.API.CONSUMER.INFO.{s}.{d}" for s, d in RT_DURABLES]
          + [f"JS.RUNTIME.API.CONSUMER.MSG.NEXT.{s}.{d}" for s, d in RT_DURABLES]
          + [f"$JS.ACK.{s}.{d}.>" for s, d in RT_DURABLES]
          + ["$KV.ELITEA_RT_V1_DEADLETTER.>", "$JS.API.STREAM.INFO.KV_ELITEA_RT_V1_DEADLETTER"]),
      rt_worker.get("allow"))
check("elitea-worker writes the dead-letter bucket only",
      [p for p in rt_worker.get("allow", []) if p.startswith("$KV.")] == ["$KV.ELITEA_RT_V1_DEADLETTER.>"])
check("JetStream syncs every write before acknowledging it (sync_interval: always)",
      all(c.get("jetstream", {}).get("sync_interval") == "always" for c in (c1, c3)), c1.get("jetstream"))
cl = c3.get("cluster", {})
check("HA: routes are tls:// with peer verification", cl.get("tls", {}).get("verify") is True and all(r.startswith("tls://") for r in cl.get("routes", [])))

def kinds(d, k):
    return [x for x in d if x["kind"] == k]
issuers = {x["metadata"]["name"]: x["spec"] for x in kinds(scale1, "Issuer")}
check("the NATS CA chain renders (selfSigned -> CA cert -> CA Issuer)", "elitea-nats-ca-selfsigned" in issuers and "ca" in issuers.get("elitea-nats-ca", {}))
ca_certs = [x for x in kinds(scale1, "Certificate") if x["spec"].get("isCA")]
check("the CA is its own, not elitea-internal-ca", ca_certs and ca_certs[0]["spec"]["secretName"] == "elitea-nats-ca")
srv = [x for x in kinds(scale1, "Certificate") if not x["spec"].get("isCA") and x["metadata"]["name"].endswith("-server")]
check("the server certificate is issued by the NATS CA Issuer", srv and srv[0]["spec"]["issuerRef"]["name"] == "elitea-nats-ca")
fqdn = f"elitea-nats.{ns}.svc.cluster.local"
check("the server certificate names the client URL host", srv and fqdn in srv[0]["spec"]["dnsNames"])
# The route identity (#1076 F5): its own certificate from its own CA.
hacerts = {x["metadata"]["name"]: x["spec"] for x in kinds(ha, "Certificate")}
haiss = {x["metadata"]["name"]: x["spec"] for x in kinds(ha, "Issuer")}
route = hacerts.get("elitea-nats-route", {})
check("scale-1: no route CA or route certificate", not [x for x in kinds(scale1, "Certificate") if "route" in x["metadata"]["name"]])
check("HA: the route CA is its own chain (not the client CA)", hacerts.get("elitea-nats-route-ca", {}).get("isCA") and haiss.get("elitea-nats-route-ca", {}).get("ca", {}).get("secretName") == "elitea-nats-route-ca")
check("HA: the route certificate is issued by the ROUTE CA", route.get("issuerRef", {}).get("name") == "elitea-nats-route-ca", route.get("issuerRef"))
check("HA: the route certificate covers the headless names and serves both route directions", "*.elitea-nats-headless" in route.get("dnsNames", []) and set(route.get("usages", [])) == {"server auth", "client auth"})
check("HA: the client-port certificate is no route certificate (server auth only, no headless names)",
      hacerts.get("elitea-nats-server", {}).get("usages") == ["server auth"] and not any("headless" in n for n in hacerts.get("elitea-nats-server", {}).get("dnsNames", [])))
rtls = c3.get("cluster", {}).get("tls", {})
check("HA: routes verify peers against the ROUTE CA in the route Secret's mount", rtls.get("ca_file") == "/etc/nats-certs/cluster/ca.crt" and rtls.get("cert_file", "").startswith("/etc/nats-certs/cluster/"), rtls)
hasts = kinds(ha, "StatefulSet")[0]["spec"]["template"]["spec"]
check("HA: the StatefulSet mounts the route Secret as the cluster TLS", {v["name"]: v.get("secret", {}).get("secretName") for v in hasts["volumes"]}.get("cluster-tls") == route.get("secretName"))
sts = kinds(scale1, "StatefulSet")[0]
mounted = {v.get("secret", {}).get("secretName") for v in sts["spec"]["template"]["spec"]["volumes"]}
check("the server mounts the certificate Secret it is issued into", srv[0]["spec"]["secretName"] in mounted)

pod_labels = sts["spec"]["template"]["metadata"]["labels"]
for label, d in (("scale-1", scale1), ("HA", ha)):
    nps = [x for x in kinds(d, "NetworkPolicy") if x["metadata"]["name"].startswith("elitea-nats")]
    check(f"{label}: an ingress NetworkPolicy renders", len(nps) == 1)
    if not nps:
        continue
    np = nps[0]["spec"]
    sel = np["podSelector"]["matchLabels"]
    check(f"{label}: it selects the NATS pods", all(pod_labels.get(k) == v for k, v in sel.items()))
    rules = {r["ports"][0]["port"]: r for r in np["ingress"]}
    names = {p["podSelector"]["matchLabels"]["app.kubernetes.io/name"] for p in rules.get(4222, {}).get("from", []) if "podSelector" in p}
    check(f"{label}: 4222 admits exactly the eight client workloads", names == {"elitea-main", "elitea-llm-gateway", "elitea-scheduler", "nats-bootstrap", "elitea-worker-python", "elitea-deepwiki", "elitea-inventory", "elitea-upgrade"}, sorted(names))
    mon = [p.get("podSelector", {}).get("matchLabels", {}) for p in rules.get(8222, {}).get("from", [])]
    check(f"{label}: 8222 (monitoring) admits the KEDA operator only", mon == [{"app": "keda-operator"}], mon)
    if label == "HA":
        check("HA: 6222 is admitted only from the NATS pods", 6222 in rules and all("namespaceSelector" not in p for p in rules[6222]["from"]))

# ── approver-policy (#1076 F3) ─────────────────────────────────────────────
check("no CertificateRequestPolicy where the API is not served (enabled: auto)", not kinds(ha, "CertificateRequestPolicy"))
ap = natsdocs("nats-ha-ap.yaml")
pols = {x["metadata"]["name"]: x["spec"] for x in kinds(ap, "CertificateRequestPolicy")}
check("approver-policy renders where the API is served", len(pols) == 5, sorted(pols))
cli = pols.get("elitea-nats-elitea-client-identities", {})
check("client identities: exactly the permission table's URI SANs, required", sorted(cli.get("allowed", {}).get("uris", {}).get("values", [])) == sorted(users) and cli["allowed"]["uris"].get("required") is True)
check("client identities: no DNS names, no CA, client auth, from the client issuer",
      "dnsNames" not in cli.get("allowed", {}) and cli.get("allowed", {}).get("isCA") is False
      and "server auth" not in cli.get("allowed", {}).get("usages", []) and cli.get("selector", {}).get("issuerRef", {}).get("name") == "elitea-nats-ca")
srvpol = pols.get("elitea-nats-elitea-server", {})
check("server: exactly the server certificate's names", sorted(srvpol.get("allowed", {}).get("dnsNames", {}).get("values", [])) == sorted(hacerts["elitea-nats-server"]["dnsNames"]))
rpol = pols.get("elitea-nats-elitea-routes", {})
check("routes: exactly the route certificate's names, from the route issuer",
      sorted(rpol.get("allowed", {}).get("dnsNames", {}).get("values", [])) == sorted(route.get("dnsNames", []))
      and rpol.get("selector", {}).get("issuerRef", {}).get("name") == "elitea-nats-route-ca")
check("the self-signed issuer may sign only the two CAs", sorted(p["allowed"]["commonName"]["value"] for n, p in pols.items() if p["allowed"].get("isCA")) == ["elitea-nats-ca", "elitea-nats-route-ca"])
role = kinds(ap, "ClusterRole")
check("cert-manager may `use` exactly these policies", role and sorted(role[0]["rules"][0]["resourceNames"]) == sorted(pols) and role[0]["rules"][0]["verbs"] == ["use"])
binding = kinds(ap, "ClusterRoleBinding")
check("the binding names cert-manager's service account", binding and binding[0]["subjects"] == [{"kind": "ServiceAccount", "name": "cert-manager", "namespace": "cert-manager"}])

# ── the bootstrap ─────────────────────────────────────────────────────────
bs = [d for d in docs("bootstrap.yaml") if (d["metadata"].get("labels") or {}).get("app.kubernetes.io/name") == "nats-bootstrap"]
# The bootstrap Certificates are NOT rendered as resources: Argo CD gates a
# hook (or any synced resource) on its health, and its Certificate check reads
# the Ready=False a new Certificate briefly carries before Issuing=True as
# Degraded, failing the sync. The Job's init container creates them from the
# ConfigMap and waits for Ready itself.
check("the bootstrap Certificates are not chart resources (no Argo CD health gate)",
      not [c for c in kinds(docs("bootstrap.yaml"), "Certificate") if c["spec"].get("commonName", "").startswith("elitea-nats-bootstrap-")],
      [c["metadata"]["name"] for c in kinds(docs("bootstrap.yaml"), "Certificate") if c["spec"].get("commonName", "").startswith("elitea-nats-bootstrap-")])
bcm = [c for c in kinds(bs, "ConfigMap") if c["metadata"]["name"] == "elitea-nats-bootstrap"]
bcmdata = bcm[0]["data"] if bcm else {}
bcerts = {}
for k, v in bcmdata.items():
    if k.startswith("certificate-") and k.endswith(".json"):
        c = json.loads(v)
        bcerts[c["spec"]["commonName"]] = c
check("the bootstrap issues one certificate per account", set(bcerts) == {f"elitea-nats-bootstrap-{a}" for a in ("main", "gateway", "runtime", "worker")}, sorted(bcerts))
def dur_hours(d):
    m = re.fullmatch(r"(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?", d or "")
    return (int(m.group(1) or 0) + int(m.group(2) or 0) / 60 + int(m.group(3) or 0) / 3600) if m and d else 1e9
for name, c in bcerts.items():
    check(f"{name}: a cert-manager Certificate", c.get("apiVersion") == "cert-manager.io/v1" and c.get("kind") == "Certificate", (c.get("apiVersion"), c.get("kind")))
    check(f"{name}: URI SAN names its account's bootstrap user", c["spec"]["uris"] == [URI(name)] and URI(name) in users)
    check(f"{name}: issued by the NATS CA Issuer", c["spec"]["issuerRef"]["name"] == "elitea-nats-ca")
    check(f"{name}: a client certificate, not a CA", c["spec"].get("isCA") is False and c["spec"].get("usages") == ["client auth"], c["spec"])
    check(f"{name}: lives at most an hour", dur_hours(c["spec"].get("duration")) <= 1, c["spec"].get("duration"))
    check(f"{name}: carries no hook annotation (the Job creates it)", not (c["metadata"].get("annotations") or {}), c["metadata"].get("annotations"))
bjob = kinds(bs, "Job")[0]
jobmeta = bjob["metadata"].get("annotations", {})
job = bjob["spec"]["template"]["spec"]
env = {e["name"]: e.get("value") for e in job["containers"][0]["env"]}
check("the bootstrap dials tls:// with no credential", env.get("NATS_URL", "").startswith("tls://") and "@" not in env.get("NATS_URL", ""))
# A YAML integer of 7+ digits renders as "1.073741824e+09" through `quote`,
# which natscli refuses: on default values the Job could not create or
# reconcile GATEWAY_BUDGET_DELTAS or budget-writeback (review of #1296).
# Every numeric value renders through `int64 | quote`.
sci = {k: v for k, v in env.items() if v is not None and re.search(r"[0-9]e\+[0-9]", str(v))}
check("no bootstrap env value renders in scientific notation", not sci, sci)
for key, want in (("NATS_DELTAS_MAX_BYTES", "1073741824"), ("NATS_DELTAS_MAX_MSGS", "5000000"),
                  ("NATS_WRITEBACK_MAX_DELIVER", "-1"), ("NATS_WRITEBACK_MAX_PENDING", "40000"),
                  ("NATS_SIGNALS_MAX_BYTES", "1073741824"), ("NATS_SIGNALS_MAX_DELIVER", "-1"),
                  ("NATS_SIGNALS_MAX_PENDING", "1000"),
                  ("NATS_SIGNALS_VOLUME_MAX_BYTES", "268435456"), ("NATS_SIGNALS_VOLUME_MAX_DELIVER", "-1"),
                  ("NATS_SIGNALS_VOLUME_MAX_PENDING", "1000")):
    check(f"bootstrap env {key} renders as the integer {want}", env.get(key) == want, env.get(key))
check("bootstrap env NATS_SIGNALS_MAX_AGE is the unclamped 7-day window by default", env.get("NATS_SIGNALS_MAX_AGE") == "168h", env.get("NATS_SIGNALS_MAX_AGE"))
check("bootstrap env NATS_SIGNALS_VOLUME_MAX_AGE is the volume stream's own 24h by default", env.get("NATS_SIGNALS_VOLUME_MAX_AGE") == "24h", env.get("NATS_SIGNALS_VOLUME_MAX_AGE"))
check("the bootstrap connects to every account", env.get("NATS_BOOTSTRAP_ACCOUNTS") == "main gateway runtime worker", env.get("NATS_BOOTSTRAP_ACCOUNTS"))
check("the bootstrap presents no single identity (NATS_TLS_*_FILE)", not any(k.startswith("NATS_TLS_") and k.endswith("_FILE") for k in env))
check("the bootstrap Job pod is what the NetworkPolicy admits", bjob["spec"]["template"]["metadata"]["labels"].get("app.kubernetes.io/name") == "nats-bootstrap")

# ── the issuer (init container) ───────────────────────────────────────────
vols = {v["name"]: v for v in job.get("volumes", [])}
inits = job.get("initContainers") or []
issue = inits[0] if inits else {}
ienv = {e["name"]: e for e in issue.get("env", [])}
imnts = {m["name"]: m for m in issue.get("volumeMounts", [])}
bmnts = {m["name"]: m for m in job["containers"][0].get("volumeMounts", [])}
check("issuer: one init container runs the issue script from the ConfigMap",
      len(inits) == 1 and issue.get("command") == ["/bin/sh", "/scripts/issue.sh"] and bcmdata.get("issue.sh", "").startswith("#!/bin/sh")
      and vols.get("scripts", {}).get("configMap", {}).get("name") == "elitea-nats-bootstrap", [i.get("name") for i in inits])
check("issuer: it reads a rendered Certificate for every account it is told to create",
      sorted((ienv.get("ACCOUNTS", {}).get("value") or "").split()) == sorted(k[len("certificate-"):-len(".json")] for k in bcmdata if k.startswith("certificate-")) == ["gateway", "main", "runtime", "worker"],
      ienv.get("ACCOUNTS"))
check("issuer: the Certificates' owner is this Job (garbage-collected with it, never renewed after)",
      ienv.get("JOB_NAME", {}).get("value") == bjob["metadata"]["name"]
      and ienv.get("JOB_UID", {}).get("valueFrom", {}).get("fieldRef", {}).get("fieldPath") == "metadata.labels['batch.kubernetes.io/controller-uid']",
      ienv.get("JOB_UID"))
script = bcmdata.get("issue.sh", "")
check("issuer: the script sets the ownerReference to the Job", 'kind: "Job", name: $job, uid: $uid' in script)
check("issuer: the script waits for Ready=True, not for a health verdict", '.type == "Ready" and .status == "True"' in script)
# #1370 and the retry that re-created a Secret behind cleanup: a leftover
# Certificate is deleted and waited for BEFORE its Secret is deleted.
cert_del = script.find('delete "$certs/$name"')
sec_del = script.find('delete "$core/$secret"')
post = script.find('call POST "$certs"')
check("issuer: a leftover Certificate goes before its Secret, and both before the new Certificate (#1370)",
      0 < cert_del < sec_del < post, (cert_del, sec_del, post))
check("issuer: the Job uses the bootstrap image (no new image)", issue.get("image") == job["containers"][0]["image"])
isc = issue.get("securityContext", {})
check("issuer: runs as non-root, read-only, with no capabilities",
      isc.get("runAsNonRoot") is True and isc.get("readOnlyRootFilesystem") is True
      and isc.get("allowPrivilegeEscalation") is False and isc.get("capabilities", {}).get("drop") == ["ALL"], isc)
check("issuer: the pod automounts no token", job.get("automountServiceAccountToken") is False)
tok = vols.get("issuer-token", {}).get("projected", {}).get("sources", [])
check("issuer: a projected token of at most 10 minutes",
      any(s.get("serviceAccountToken", {}).get("expirationSeconds", 1e9) <= 600 for s in tok), tok)
check("issuer: only the init container mounts the token", "issuer-token" in imnts and "issuer-token" not in bmnts)
check("issuer: the identities are handed over in memory",
      vols.get("nats-client-tls", {}).get("emptyDir", {}).get("medium") == "Memory"
      and imnts.get("nats-client-tls", {}).get("mountPath") == ienv.get("OUT_DIR", {}).get("value"), vols.get("nats-client-tls"))
check("issuer: the bootstrap reads them, read-only, at NATS_TLS_DIR",
      bmnts.get("nats-client-tls", {}).get("mountPath") == env.get("NATS_TLS_DIR") and bmnts["nats-client-tls"].get("readOnly") is True, bmnts.get("nats-client-tls"))
check("issuer: the bootstrap mounts no Secret volume", not [v for v in vols.values() if "secret" in v], [n for n, v in vols.items() if "secret" in v])

il = [d for d in docs("bootstrap.yaml") if (d["metadata"].get("labels") or {}).get("app.kubernetes.io/name") == "nats-bootstrap-issuer"]
check("issuer: a ServiceAccount, a Role and a RoleBinding", sorted(d["kind"] for d in il) == ["Role", "RoleBinding", "ServiceAccount"], sorted(d["kind"] for d in il))
bsecrets = sorted(c["spec"]["secretName"] for c in bcerts.values())
bcertnames = sorted(c["metadata"]["name"] for c in bcerts.values())
irole = kinds(il, "Role")
norm = lambda rules: sorted((json.dumps(dict(r, resourceNames=sorted(r.get("resourceNames", []))), sort_keys=True) for r in rules))
check("issuer: the Role reads and deletes only the bootstrap Certificates and Secrets, by name, and may create Certificates",
      irole and norm(irole[0]["rules"]) == norm([
          {"apiGroups": ["cert-manager.io"], "resources": ["certificates"], "resourceNames": bcertnames, "verbs": ["get", "delete"]},
          {"apiGroups": ["cert-manager.io"], "resources": ["certificates"], "verbs": ["create"]},
          {"apiGroups": [""], "resources": ["secrets"], "resourceNames": bsecrets, "verbs": ["get", "delete"]}]),
      irole and irole[0]["rules"])
isa = kinds(il, "ServiceAccount")
irb = kinds(il, "RoleBinding")
check("issuer: the Job runs as the issuer ServiceAccount", isa and job.get("serviceAccountName") == isa[0]["metadata"]["name"], job.get("serviceAccountName"))
check("issuer: the ServiceAccount automounts no token", isa and isa[0].get("automountServiceAccountToken") is False)
check("issuer: the RoleBinding binds the issuer ServiceAccount to the issuer Role",
      irb and irole and irb[0]["roleRef"]["name"] == irole[0]["metadata"]["name"]
      and irb[0]["subjects"] == [{"kind": "ServiceAccount", "name": job.get("serviceAccountName"), "namespace": ns}], irb and irb[0])
jweight = int(jobmeta.get("helm.sh/hook-weight", "0"))
for d in il:
    a = d["metadata"].get("annotations", {})
    check(f"issuer: {d['kind']} exists only while the hook phase runs",
          "hook-succeeded" in a.get("helm.sh/hook-delete-policy", "") and "HookSucceeded" in a.get("argocd.argoproj.io/hook-delete-policy", ""), a)
    # Helm: the Job's phase, a lower weight. Argo CD: a Sync hook in an
    # earlier wave than the Job.
    check(f"issuer: {d['kind']} exists before the Job (Helm weight, Argo CD wave)",
          a.get("helm.sh/hook") == jobmeta.get("helm.sh/hook") and int(a.get("helm.sh/hook-weight", "0")) < jweight
          and a.get("argocd.argoproj.io/hook") == "Sync" and int(a.get("argocd.argoproj.io/sync-wave", "0")) < int(jobmeta.get("argocd.argoproj.io/sync-wave", "0")), a)

# The admission policy: off by default (cluster-scoped), and when on it
# admits, for the issuer's ServiceAccount alone, exactly the four rendered
# identities.
check("issuer policy: not rendered by default (cluster-scoped, opt-in)",
      not [d for d in docs("bootstrap.yaml") if d["kind"].startswith("ValidatingAdmissionPolicy")])
check("issuer policy: auto renders nothing where the API is not served",
      not [d for d in docs("issuer-policy-unserved.yaml") if d["kind"].startswith("ValidatingAdmissionPolicy")])
ip = docs("issuer-policy.yaml")
vap = kinds(ip, "ValidatingAdmissionPolicy")
vapb = kinds(ip, "ValidatingAdmissionPolicyBinding")
check("issuer policy: a policy and a Deny binding", len(vap) == 1 and len(vapb) == 1 and vapb[0]["spec"]["policyName"] == vap[0]["metadata"]["name"]
      and vapb[0]["spec"]["validationActions"] == ["Deny"], [d["kind"] for d in ip if d["kind"].startswith("Validating")])
vspec = vap[0]["spec"] if vap else {}
check("issuer policy: fails closed, on Certificate create and update in this namespace",
      vspec.get("failurePolicy") == "Fail"
      and vspec.get("matchConstraints", {}).get("namespaceSelector", {}).get("matchLabels") == {"kubernetes.io/metadata.name": ns}
      and vspec.get("matchConstraints", {}).get("resourceRules") == [{"apiGroups": ["cert-manager.io"], "apiVersions": ["*"], "operations": ["CREATE", "UPDATE"], "resources": ["certificates"]}],
      vspec.get("matchConstraints"))
check("issuer policy: applies to the issuer ServiceAccount only",
      [m["expression"] for m in vspec.get("matchConditions", [])] == [f"request.userInfo.username == 'system:serviceaccount:{ns}:{job.get('serviceAccountName')}'"],
      vspec.get("matchConditions"))
allowed = next((v["expression"] for v in vspec.get("variables", []) if v["name"] == "allowed"), "")
for name, c in bcerts.items():
    check(f"issuer policy: admits {name} with its own Secret, common name and URI SAN",
          f"'{c['metadata']['name']}': ['{c['spec']['secretName']}', '{c['spec']['commonName']}', '{c['spec']['uris'][0]}']" in allowed, allowed)
vexpr = " ".join(v["expression"] for v in vspec.get("validations", []))
check("issuer policy: pins the issuer, the duration, client auth and no other SAN or CA",
      "object.spec.issuerRef.name == 'elitea-nats-ca'" in vexpr and "object.spec.duration == '1h'" in vexpr
      and "object.spec.usages == ['client auth']" in vexpr and "!has(object.spec.dnsNames)" in vexpr and "object.spec.isCA == false" in vexpr, vexpr)
check("issuer policy: in place before the Job on Argo CD",
      all(int(d["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]) < int(jobmeta.get("argocd.argoproj.io/sync-wave", "0")) for d in vap + vapb))

# The bootstrap Job's egress policy: off by default; on, it selects the Job's
# pod and opens DNS, the bundled NATS client port and the listed API server
# endpoints, before the Job on Argo CD.
EGRESS_NAME = "elitea-nats-bootstrap-egress"
check("bootstrap egress policy: not rendered by default",
      not [d for d in docs("bootstrap.yaml") if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == EGRESS_NAME])
ep = [d for d in docs("bootstrap-egress.yaml") if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == EGRESS_NAME]
espec = ep[0]["spec"] if ep else {}
podlabels = bjob["spec"]["template"]["metadata"]["labels"]
sel = espec.get("podSelector", {}).get("matchLabels", {})
check("bootstrap egress policy: selects the bootstrap Job's pod (name + instance)",
      sel and sel == {"app.kubernetes.io/name": "nats-bootstrap", "app.kubernetes.io/instance": "elitea"}
      and all(podlabels.get(k) == v for k, v in sel.items()), (sel, podlabels))
check("bootstrap egress policy: Egress only", espec.get("policyTypes") == ["Egress"], espec.get("policyTypes"))
erules = espec.get("egress", [])
port_set = lambda r: sorted((p.get("protocol"), p.get("port")) for p in r.get("ports", []))
check("bootstrap egress policy: DNS", any(port_set(r) == [("TCP", 53), ("UDP", 53)] for r in erules), erules)
check("bootstrap egress policy: the bundled NATS server's 4222",
      any(port_set(r) == [("TCP", 4222)] and any((t.get("podSelector") or {}).get("matchLabels", {}).get("app.kubernetes.io/component") == "nats"
                                                and (t.get("namespaceSelector") or {}).get("matchLabels") == {"kubernetes.io/metadata.name": ns} for t in r.get("to", []))
          for r in erules), erules)
check("bootstrap egress policy: the listed API server endpoints on 443 and 6443",
      any(port_set(r) == [("TCP", 443), ("TCP", 6443)] and [t.get("ipBlock", {}).get("cidr") for t in r.get("to", [])] == ["10.0.0.2/32", "10.0.0.3/32"] for r in erules), erules)
check("bootstrap egress policy: in place before the Job on Argo CD",
      ep and int(ep[0]["metadata"]["annotations"]["argocd.argoproj.io/sync-wave"]) < int(jobmeta.get("argocd.argoproj.io/sync-wave", "0"))
      and not (ep[0]["metadata"].get("annotations") or {}).get("argocd.argoproj.io/hook")
      and not (ep[0]["metadata"].get("annotations") or {}).get("helm.sh/hook"), ep and ep[0]["metadata"])
# natsBootstrap.natsUrl elsewhere: no rule for the bundled pods, the operator's
# rule instead, and dnsEgress replaces the kube-dns rule.
eo = [d for d in docs("bootstrap-egress-own.yaml") if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == EGRESS_NAME]
eorules = eo[0]["spec"]["egress"] if eo else []
check("bootstrap egress policy: natsUrl elsewhere drops the bundled 4222 rule, keeps extraEgress",
      eo and not any("to" in r and port_set(r) == [("TCP", 4222)] for r in eorules) and {"ports": [{"port": 4222}]} in eorules, eorules)
check("bootstrap egress policy: dnsEgress replaces the kube-dns rule",
      eo and {"ports": [{"port": 5353}]} in eorules and not any(port_set(r) == [("TCP", 53), ("UDP", 53)] for r in eorules), eorules)

# certificate.create=false: your Secrets, mounted as they are, no issuer.
oj = [d for d in docs("own-certs.yaml") if d["kind"] == "Job" and d["metadata"]["name"] == "elitea-nats-bootstrap"]
ospec = oj[0]["spec"]["template"]["spec"] if oj else {}
check("bootstrap: certificate.create=false mounts the named Secrets and runs no issuer",
      oj and not ospec.get("initContainers") and sorted(v["secret"]["secretName"] for v in ospec.get("volumes", []) if "secret" in v) == ["g", "m", "r", "w"],
      ospec.get("volumes"))
check("bootstrap: certificate.create=false renders no Certificate to create",
      not [k for c in kinds(docs("own-certs.yaml"), "ConfigMap") for k in (c.get("data") or {}) if k.startswith("certificate-") or k == "issue.sh"])


# ── the platform──────────────────────────────────────────────────────────
el = docs("elitea.yaml")
certs = {c["spec"]["commonName"]: c for c in kinds(el, "Certificate") if c["spec"].get("uris") and not c["spec"]["commonName"].startswith("elitea-nats-bootstrap-")}
want = {"elitea-main", "elitea-llm-gateway", "elitea-scheduler"}
check("the platform issues a NATS certificate for each client", set(certs) == want, sorted(certs))
for ident, c in certs.items():
    check(f"{ident}: URI SAN names its user in the permission table", c["spec"]["uris"] == [URI(ident)] and URI(ident) in users)
    check(f"{ident}: issued by the NATS CA Issuer, not elitea-internal-ca", c["spec"]["issuerRef"]["name"] == "elitea-nats-ca")
deps = {d["metadata"]["name"]: d for d in kinds(el, "Deployment")}
cms = {d["metadata"]["name"]: d.get("data", {}) for d in kinds(el, "ConfigMap")}
prefix = {"elitea-main": ("ELITEA_EVENTS", "elitea-main-config", "ELITEA_EVENTS_NATS_URL"),
          "elitea-llm-gateway": ("GATEWAY", None, "GATEWAY_NATS_URL"),
          "elitea-scheduler": ("GATEWAY", "elitea-scheduler-config", "GATEWAY_NATS_URL")}
for ident, (pfx, cm, urlvar) in prefix.items():
    d = deps.get(ident)
    if not d:
        check(f"{ident}: Deployment renders", False)
        continue
    spec = d["spec"]["template"]["spec"]
    ctr = spec["containers"][0]
    np_names = {p["podSelector"]["matchLabels"]["app.kubernetes.io/name"]
                for r in kinds(scale1, "NetworkPolicy")[0]["spec"]["ingress"] if r["ports"][0]["port"] == 4222
                for p in r["from"] if "podSelector" in p}
    check(f"{ident}: pod label is one the NATS NetworkPolicy admits", d["spec"]["template"]["metadata"]["labels"].get("app.kubernetes.io/name") in np_names)
    vol = [v for v in spec.get("volumes", []) if v["name"] == "nats-client-tls"]
    mnt = [m for m in ctr.get("volumeMounts", []) if m["name"] == "nats-client-tls"]
    check(f"{ident}: mounts the Secret its Certificate writes", vol and vol[0]["secret"]["secretName"] == certs[ident]["spec"]["secretName"] and mnt)
    envmap = {e["name"]: e.get("value") for e in ctr.get("env", [])}
    if cm:
        envmap.update(cms.get(cm, {}))
    files = [envmap.get(f"{pfx}_NATS_TLS_{k}_FILE") for k in ("CA", "CERT", "KEY")]
    base = mnt[0]["mountPath"] if mnt else "<unmounted>"
    check(f"{ident}: {pfx}_NATS_TLS_* point into the mount", files == [f"{base}/ca.crt", f"{base}/tls.crt", f"{base}/tls.key"], files)
    url = envmap.get(urlvar, "")
    check(f"{ident}: {urlvar} is tls://{fqdn}:4222, no credential", url == f"tls://{fqdn}:4222", url)

# ── the sub-application hosts' identities (#1359) ─────────────────────────
sa = docs("elitea-subapp.yaml")
sacerts = {c["spec"]["commonName"]: c for c in kinds(sa, "Certificate") if c["spec"].get("uris")}
sadeps = {d["metadata"]["name"]: d for d in kinds(sa, "Deployment")}
sa_np = {p["podSelector"]["matchLabels"]["app.kubernetes.io/name"]
         for r in kinds(scale1, "NetworkPolicy")[0]["spec"]["ingress"] if r["ports"][0]["port"] == 4222
         for p in r["from"] if "podSelector" in p}
for app in ("deepwiki", "inventory"):
    ident, pfx = f"elitea-{app}", f"ELITEA_{app.upper()}"
    c = sacerts.get(ident)
    check(f"{ident}: gets its NATS certificate, its URI SAN a SUBAPP user", c is not None and c["spec"]["uris"] == [URI(ident)] and URI(ident) in users, sorted(sacerts))
    d = sadeps.get(ident)
    if not (c and d):
        continue
    check(f"{ident}: issued by the NATS CA Issuer", c["spec"]["issuerRef"]["name"] == "elitea-nats-ca")
    check(f"{ident}: pod label is one the NATS NetworkPolicy admits", d["spec"]["template"]["metadata"]["labels"].get("app.kubernetes.io/name") in sa_np)
    spec = d["spec"]["template"]["spec"]
    ctr = spec["containers"][0]
    vol = [v for v in spec.get("volumes", []) if v["name"] == "nats-client-tls"]
    mnt = [m for m in ctr.get("volumeMounts", []) if m["name"] == "nats-client-tls"]
    check(f"{ident}: the host mounts the Secret its Certificate writes", vol and vol[0]["secret"]["secretName"] == c["spec"]["secretName"] and mnt)
    envmap = {e["name"]: e.get("value") for e in ctr.get("env", [])}
    base = mnt[0]["mountPath"] if mnt else "<unmounted>"
    files = [envmap.get(f"{pfx}_NATS_TLS_{k}_FILE") for k in ("CA", "CERT", "KEY")]
    check(f"{ident}: {pfx}_NATS_TLS_* point into the mount", files == [f"{base}/ca.crt", f"{base}/tls.crt", f"{base}/tls.key"], files)
    check(f"{ident}: {pfx}_NATS_URL is tls://{fqdn}:4222, no credential", envmap.get(f"{pfx}_NATS_URL") == f"tls://{fqdn}:4222", envmap.get(f"{pfx}_NATS_URL"))

# ── the runtime command bus's identities (standalone profile) ─────────────
rt = docs("elitea-runtime.yaml")
rtcerts = {c["spec"]["commonName"]: c for c in kinds(rt, "Certificate") if c["spec"].get("uris")}
check("runtime on: elitea-main-runtime gets its own NATS certificate", "elitea-main-runtime" in rtcerts, sorted(rtcerts))
mc = rtcerts.get("elitea-main-runtime")
if mc:
    check("elitea-main-runtime: URI SAN names its user in the permission table", mc["spec"]["uris"] == [URI("elitea-main-runtime")] and URI("elitea-main-runtime") in users)
    check("elitea-main-runtime: issued by the NATS CA Issuer", mc["spec"]["issuerRef"]["name"] == "elitea-nats-ca")
    rdeps = {d["metadata"]["name"]: d for d in kinds(rt, "Deployment")}
    rcms = {d["metadata"]["name"]: d.get("data", {}) for d in kinds(rt, "ConfigMap")}
    md = rdeps.get("elitea-main")
    spec = md["spec"]["template"]["spec"] if md else {}
    vol = [v for v in spec.get("volumes", []) if v["name"] == "runtime-nats-client-tls"]
    mnt = [m for m in (spec.get("containers") or [{}])[0].get("volumeMounts", []) if m["name"] == "runtime-nats-client-tls"]
    check("elitea-main mounts the runtime identity's Secret", vol and vol[0]["secret"]["secretName"] == mc["spec"]["secretName"] and mnt)
    env = {}
    for d in rcms.values():
        env.update({k: v for k, v in d.items() if k.startswith("ELITEA_RUNTIME_NATS")})
    base = mnt[0]["mountPath"] if mnt else "<unmounted>"
    check("ELITEA_RUNTIME_NATS_TLS_* point into its mount",
          [env.get(f"ELITEA_RUNTIME_NATS_TLS_{k}_FILE") for k in ("CA", "CERT", "KEY")] == [f"{base}/ca.crt", f"{base}/tls.crt", f"{base}/tls.key"], env)
    check(f"ELITEA_RUNTIME_NATS_URL is tls://{fqdn}:4222, no credential", env.get("ELITEA_RUNTIME_NATS_URL") == f"tls://{fqdn}:4222", env.get("ELITEA_RUNTIME_NATS_URL"))

wc = rtcerts.get("elitea-worker")
check("worker on: elitea-worker gets its NATS certificate", wc is not None and wc["spec"]["uris"] == [URI("elitea-worker")] and URI("elitea-worker") in users, sorted(rtcerts))
if wc:
    wd = {d["metadata"]["name"]: d for d in kinds(rt, "Deployment")}.get("elitea-worker")
    wspec = wd["spec"]["template"]["spec"] if wd else {}
    wvol = [v for v in wspec.get("volumes", []) if v["name"] == "nats-client-tls"]
    check("the worker mounts the Secret its Certificate writes", wvol and wvol[0]["secret"]["secretName"] == wc["spec"]["secretName"])
    check("the worker pod label is one the NATS NetworkPolicy admits", wd and wd["spec"]["template"]["metadata"]["labels"].get("app.kubernetes.io/name") == "elitea-worker-python")
    rj = [json.loads(d["data"]["runtime.json"]) for d in kinds(rt, "ConfigMap") if "runtime.json" in (d.get("data") or {})]
    check("runtime.json dials tls:// with the mounted identity", rj and rj[0]["nats_url"] == f"tls://{fqdn}:4222" and rj[0]["nats_certificate_path"].endswith("/tls.crt"), rj[0] if rj else None)

# ── the env names the code builds (R7) ────────────────────────────────────
# natsconn.FromEnv / EnvNames build <PREFIX>_NATS_TLS_{CA,CERT,KEY}_FILE by
# concatenation, so no grep of the code finds them and the env-drift gate
# cannot compare them with the chart. Read every prefix the services pass to
# natsconn (a string literal or a constant), and require the rendered chart
# to set all three names for each.
root = pathlib.Path(sys.argv[3]).parents[2]
call = re.compile(r"natsconn\.(?:FromEnv|EnvNames)\(\s*(\"[A-Z_]+\"|[A-Za-z_][A-Za-z0-9_.]*)")
prefixes, sites = set(), 0
for go in (root / "services").rglob("*.go"):
    if go.name.endswith("_test.go") or "/vendor/" in str(go):
        continue
    text = go.read_text(errors="replace")
    for m in call.finditer(text):
        sites += 1
        arg = m.group(1)
        if arg.startswith('"'):
            prefixes.add(arg.strip('"'))
            continue
        pkgdir, name = (root / "libs/go/natsconn", arg.split(".", 1)[1]) if arg.startswith("natsconn.") else (go.parent, arg)
        found = None
        for src in pkgdir.glob("*.go"):
            hit = re.search(r"\b" + re.escape(name) + r"\s*=\s*\"([A-Z_]+)\"", src.read_text(errors="replace"))
            if hit:
                found = hit.group(1)
                break
        check(f"env prefix {arg} ({go.relative_to(root)}) resolves to a string", found, arg)
        if found:
            prefixes.add(found)
check("the code passes natsconn a prefix at three or more call sites (else this check reads nothing)", sites >= 3, sites)
rendered_env = set()
for d in kinds(el, "Deployment"):
    for c in d["spec"]["template"]["spec"]["containers"]:
        rendered_env |= {e["name"] for e in c.get("env", [])}
for data in cms.values():
    rendered_env |= set(data)
# The runtime plane's producer identity (ELITEA_RUNTIME) renders only with the
# runtime plane on: the standalone profile's render.
for d in kinds(docs("elitea-runtime.yaml"), "Deployment"):
    for c in d["spec"]["template"]["spec"]["containers"]:
        rendered_env |= {e["name"] for e in c.get("env", [])}
for d in kinds(docs("elitea-runtime.yaml"), "ConfigMap"):
    rendered_env |= set(d.get("data", {}) or {})
for d in kinds(docs("elitea-subapp.yaml"), "Deployment"):
    for c in d["spec"]["template"]["spec"]["containers"]:
        rendered_env |= {e["name"] for e in c.get("env", [])}
for p in sorted(prefixes):
    names = [f"{p}_NATS_TLS_{k}_FILE" for k in ("CA", "CERT", "KEY")]
    check(f"the chart renders all three of {p}_NATS_TLS_*_FILE the code builds", all(n in rendered_env for n in names), [n for n in names if n not in rendered_env])
check("the prefixes the code uses are the ones this suite expects", prefixes == {"ELITEA_EVENTS", "GATEWAY", "ELITEA_RUNTIME", "ELITEA_DEEPWIKI", "ELITEA_INVENTORY"}, sorted(prefixes))
# The scheduler opens JetStream with natsconn.SchedulerGatewayJSAPIPrefix; the
# SCHEDULER imports must map GATEWAY's consumer API under that same prefix,
# or every bind answers "JetStream not enabled for account".
hit = re.search(r'SchedulerGatewayJSAPIPrefix\s*=\s*"([^"]+)"', (root / "libs/go/natsconn/natsconn.go").read_text())
code_prefix = hit.group(1) if hit else None
tos = [i.get("to", "") for i in accts["SCHEDULER"].get("imports", []) if "$JS.API." in i["service"]["subject"]]
check("the SCHEDULER imports use the scheduler code's JetStream API prefix", code_prefix and tos and all(t.startswith(code_prefix + ".") for t in tos), (code_prefix, tos))
# elitea-main drains the security-signal stream with natsconn.MainGatewayJSAPIPrefix
# (ADR-0058 E1.2): the MAIN service imports must map the consumer API under it.
hit = re.search(r'MainGatewayJSAPIPrefix\s*=\s*"([^"]+)"', (root / "libs/go/natsconn/natsconn.go").read_text())
main_prefix = hit.group(1) if hit else None
mtos = [i.get("to", "") for i in accts["MAIN"].get("imports", []) if "$JS.API." in i.get("service", {}).get("subject", "")]
check("the MAIN service imports use elitea-main's JetStream API prefix", main_prefix and len(mtos) == 4 and all(t.startswith(main_prefix + ".") for t in mtos), (main_prefix, mtos))
# Likewise the workers (#1081 review S1): natsconn.WorkerRuntimeJSAPIPrefix,
# the Rust worker's own constant, and the WORKER
# imports must all name the same prefix, or a secured worker's bind answers
# "JetStream not enabled" / no responders.
hit = re.search(r'WorkerRuntimeJSAPIPrefix\s*=\s*"([^"]+)"', (root / "libs/go/natsconn/natsconn.go").read_text())
wprefix = hit.group(1) if hit else None
wtos = [i.get("to", "") for i in accts["WORKER"].get("imports", []) if "$JS.API." in i["service"]["subject"]]
check("the WORKER imports use natsconn.WorkerRuntimeJSAPIPrefix", wprefix and wtos and all(t.startswith(wprefix + ".") for t in wtos), (wprefix, wtos))
rs = re.search(r'RUNTIME_API_PREFIX:\s*&str\s*=\s*"([^"]+)"', (root / "services/elitea-worker-rust/src/transport/command_bus.rs").read_text())
check("the Rust worker's prefix is the chart's", rs and rs.group(1) == wprefix, rs and rs.group(1))

# ── one NATS server version everywhere (R9) ───────────────────────────────
# The chart pins the server; CI's plaintext suites, the secured tests' server
# binary and compose must run the same one, or a test passes on a server the
# cluster does not run.
pins = {(yaml.safe_load(open(root / "deploy/helm/elitea" / f)).get("nats", {}).get("container", {}).get("image", {}).get("tag")) for f in ("values.yaml", "values-nats-ha.yaml")} - {None}
check("both NATS profiles pin one server image", len(pins) == 1, pins)
pin = next(iter(pins))
image_re = re.compile(r"\bnats:(2\.[0-9][0-9A-Za-z.\-]*)")
seen = {}
for rel in (".github/workflows", "deploy", "scripts"):
    for f in (root / rel).rglob("*"):
        if f.suffix not in (".yml", ".yaml", ".sh") or "/charts/" in str(f) or "/helm/" in str(f):
            continue
        for m in image_re.finditer(f.read_text(errors="replace")):
            seen.setdefault(m.group(1), set()).add(str(f.relative_to(root)))
check("CI, compose and the test scripts run the chart's NATS image (found some)", seen, seen)
# The -alpine variant of the pinned release is the same server binary with a
# shell: CI's service container needs one for its health check (#1457).
for tag, files in sorted(seen.items()):
    check(f"nats:{tag} is the chart's pin nats:{pin}", tag in (pin, f"{pin}-alpine"), sorted(files))
# The pin is the scratch image: nothing can exec inside the server container.
# Each compose file that runs the server must therefore carry no healthcheck on
# it, and must probe readiness from the nats-health sidecar instead.
for rel in ("deploy/docker-compose.yml", "deploy/docker-compose.e2e-standalone.yml", "deploy/docker-compose.standalone-full.yml"):
    svcs = yaml.safe_load(open(root / rel))["services"]
    check(f"{rel}: the scratch NATS server carries no in-container healthcheck", "healthcheck" not in svcs.get("nats", {}), svcs.get("nats", {}).get("healthcheck"))
    hc = svcs.get("nats-health", {}).get("healthcheck", {}).get("test", [])
    check(f"{rel}: nats-health probes http://nats:8222/healthz from outside", any("http://nats:8222/healthz" in str(t) for t in hc), hc)

# ── the Argo CD sample ────────────────────────────────────────────────────
def app(f):
    return yaml.safe_load(open(apps / f))
check("argocd: one platform Application; NATS and its bootstrap are the chart's, not Applications of their own",
      sorted(f.name for f in apps.glob("*.yaml")) == ["elitea.yaml"], sorted(f.name for f in apps.glob("*.yaml")))
eparams = {p["name"]: p["value"] for p in app("elitea.yaml")["spec"]["source"].get("helm", {}).get("parameters", [])}
check("argocd: the sample keeps the bundled NATS", eparams.get("nats.enabled", "true") == "true", eparams.get("nats.enabled"))
# The NATS server, its certificates and the bootstrap converge in one Argo CD
# wave ahead of the workloads (wave 0), which bind the assets the bootstrap
# creates; and the bootstrap is a Sync hook, because a PostSync one waits for
# workloads that wait for it.
wave = lambda x: int((x["metadata"].get("annotations") or {}).get("argocd.argoproj.io/sync-wave", "0"))
# The issuer's ServiceAccount, Role and RoleBinding are one wave earlier, on purpose (asserted above).
natsobjs = [x for x in el if x["metadata"]["name"].startswith("elitea-nats") and not x["metadata"]["name"].endswith("-nats-client")
            and (x["metadata"].get("labels") or {}).get("app.kubernetes.io/name") != "nats-bootstrap-issuer"]
check("argocd: every NATS server and bootstrap object is in wave -10", natsobjs and all(wave(x) == -10 for x in natsobjs if x["kind"] != "ConfigMap" or x["metadata"]["name"] != "elitea-nats-bootstrap"),
      sorted((x["kind"], x["metadata"]["name"], wave(x)) for x in natsobjs if wave(x) != -10))
check("argocd: the bootstrap Job is a Sync hook", jobmeta.get("argocd.argoproj.io/hook") == "Sync", jobmeta)

# Docker retains the store when its container is replaced, as the PVC does.
for filename in ("docker-compose.yml", "docker-compose.standalone-full.yml"):
    compose = yaml.safe_load((root / "deploy" / filename).read_text())
    server = compose["services"]["nats"]
    volumes = [entry.split(":") for entry in server.get("volumes", [])]
    stores = [entry for entry in volumes if len(entry) >= 2 and entry[1] == "/data"]
    check(f"{filename}: JetStream has one declared named volume", len(stores) == 1 and stores[0][0] in compose.get("volumes", {}), stores)
    check(f"{filename}: the local store config is mounted read-only", ["./runtime/nats-local.conf", "/etc/nats-config/nats.conf", "ro"] in volumes, volumes)
    check(f"{filename}: NATS loads the mounted config", server["command"] == ["-c", "/etc/nats-config/nats.conf"], server["command"])
secure = yaml.safe_load((root / "deploy/docker-compose.nats-secure.yml").read_text())["services"]["nats"]
check("the secure overlay preserves persistent JetStream storage", not any(entry.split(":")[0] == "/data" for entry in secure.get("tmpfs", [])), secure.get("tmpfs"))
local_config = (root / "deploy/runtime/nats-local.conf").read_text()
check("local JetStream writes sync before acknowledgment", re.search(r"^\s*sync_interval:\s*always\s*$", local_config, re.M) is not None, "sync_interval")
check("local JetStream uses the persistent mount", re.search(r'^\s*store_dir:\s*"/data"\s*$', local_config, re.M) is not None, "store_dir")

# ── report ────────────────────────────────────────────────────────────────
for line in open(tmp / "refusals"):
    status, name, *rest = line.rstrip("\n").split("\t")
    results.append((f"refusal: {name}", status == "ok", " ".join(rest) or status))
failed = [r for r in results if not r[1]]
for name, ok, detail in results:
    print(("  ok: " if ok else "  FAIL: ") + name + ("" if ok or not detail else f" — {detail}"))
FLOOR = 60
print(f"render-nats-security: {len(results)} assertion(s), {len(failed)} failed")
if len(results) < FLOOR:
    sys.exit(f"only {len(results)} assertion(s) ran, under the floor of {FLOOR}: an assertion stopped running")
sys.exit(1 if failed else 0)
PY
