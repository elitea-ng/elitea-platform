#!/usr/bin/env bash
# A local Kubernetes stack installed from THIS repository's Helm chart on its
# SHIPPED DEFAULTS (S10): elitea-main with its runtime plane, elitea-vector and
# the bundled Qdrant, and the DeepWiki and Inventory providers (ADR-0023):
#
#   * the provider pod is TWO containers — the Go sub-application host
#     (ghcr.io/elitea-ng/elitea-subapp-host) with ELITEA_DEEPWIKI_RUNNER=native,
#     and the Rust-native engine sidecar
#     (ghcr.io/elitea-ng/elitea-deepwiki-engine-native) reached over a Unix
#     socket the two share;
#   * the facade -> provider hop is mutually authenticated, with both
#     certificates issued by cert-manager from one internal CA ClusterIssuer,
#     exactly as templates/deepwiki/certificates.yaml asks for;
#   * every runtime-CA certificate (the providers' callback client, the
#     elitea-vector pair, Qdrant's TLS) is issued by cert-manager from a second
#     ClusterIssuer, elitea-runtime-ca, backed by gen-runtime-certs.sh's CA:
#     nothing is minted by hand for the chart;
#   * both engine sidecars run their FIXTURE runners, so a generation completes
#     with no LLM and no git host;
#   * the provider uploads its pages over gRPC on elitea-main's platform
#     listener (#1359 U5), so elitea-main runs its runtime plane, on the
#     NATS JetStream the chart bundles (nats + natsBootstrap).
#
#   deploy/kind/kind-stack.sh up       # build, load, install, seed  (~6-9 min cold)
#   deploy/kind/kind-stack.sh verify   # prove the claims below (and that the
#                                      # bundled KEDA scales DeepWiki, S11)
#   deploy/kind/kind-stack.sh down     # delete the cluster
#
# podman by default (this machine has no docker); KIND_ENGINE=docker switches
# every build/save/exec to docker, which is what the CI runner has
# (.github/workflows/helm-install-smoke.yml). kind's provider follows the engine.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

CLUSTER="${KIND_CLUSTER:-elitea-kind}"
NS="${KIND_NAMESPACE:-elitea}"
RELEASE="${KIND_RELEASE:-elitea}"
TAG="${KIND_IMAGE_TAG:-kind}"
CERT_MANAGER_VERSION="${CERT_MANAGER_VERSION:-v1.19.2}"

HOST_IMAGE="ghcr.io/elitea-ng/elitea-subapp-host:${TAG}"
MAIN_IMAGE="ghcr.io/elitea-ng/elitea-main:${TAG}"
# The native engine: the sidecar (deepwiki.engine.runner=fixture, so no LLM
# and no git host) and the migration Job (`migrate`), one image for both.
# A cold build compiles ~420 crates. See README.md, "Known limits".
ENGINE_IMAGE="ghcr.io/elitea-ng/elitea-deepwiki-engine-native:${TAG}"
# The Inventory engine sidecar (inventory.engine.runner=fixture) and its
# migrate Job, and elitea-vector, the only Qdrant client.
INVENTORY_ENGINE_IMAGE="ghcr.io/elitea-ng/elitea-inventory-engine:${TAG}"
VECTOR_IMAGE="ghcr.io/elitea-ng/elitea-vector:${TAG}"

# The seeded credential. The row is written by seed.sql in the v2 format
# (issue 3523); the bearer is rebuilt from it below.
PAT_UUID="4b1d0000-0000-4000-8000-00000000d0c5"
# The 32-byte fixture secret seed.sql stores the SHA-256 of.
PAT_SECRET="kind-verify-fixture-secret-00001"
RUNTIME_MATERIAL_DIR="${REPO_ROOT}/deploy/certs/runtime"
# ADR-0068: ids are GUIDs. The public project and the toolkit that the seed
# creates have the fixed GUID of a test number (lib/test-guids.sh); the project
# that the install creates ("Default Project", where the wiki lives) has a random
# one, which `resolve_project_id` reads from the database once the seed has run.
# The code toolkit is a configuration: it keeps its integer id.
PUBLIC_PROJECT_ID=""
PROJECT_ID=""
TOOLKIT_ID=""
CODE_TOOLKIT_ID="00000000-0000-4000-8000-000000009010"
WIKI_ID="acme--e2e-generated--main"
BUCKET="wiki-artifacts"

ENGINE="${KIND_ENGINE:-podman}"
# Every engine difference is decided HERE, once. podman's `save` needs the
# archive format spelled out and kind needs the provider override; docker
# needs neither, and `kind load docker-image` streams straight from its
# daemon with no archive on disk.
case "$ENGINE" in
  podman) export KIND_EXPERIMENTAL_PROVIDER=podman ;;
  docker) unset KIND_EXPERIMENTAL_PROVIDER ;;
  *) printf '\nERROR: KIND_ENGINE must be podman or docker (got %s)\n' "$ENGINE" >&2; exit 1 ;;
esac

say()  { printf '\n\033[1m== %s\033[0m\n' "$*"; }
note() { printf '   %s\n' "$*"; }
die()  { printf '\nERROR: %s\n' "$*" >&2; exit 1; }

kc() { kubectl --context "kind-${CLUSTER}" "$@"; }

# shellcheck source=../scripts/lib/stack-secrets.sh
. "${REPO_ROOT}/deploy/scripts/lib/stack-secrets.sh"
. "${REPO_ROOT}/deploy/scripts/lib/test-guids.sh"
PUBLIC_PROJECT_ID="$(test_guid 99)"
TOOLKIT_ID="$(test_guid 9002)"
SEED_PRELUDE="${REPO_ROOT}/apps/elitea-web/scripts/lib/e2e-seed-prelude.sql"

# kind_secret NAME KEY KIND — the value of data key KEY in Secret NAME, or a
# new random one when the Secret or the key does not exist yet. No value is
# committed (#2958): a cluster keeps the values it was installed with across
# `up` runs, and a new cluster gets new ones. KIND is b64 or fernet, as in
# deploy/scripts/lib/stack-secrets.sh.
kind_secret() {
  local current
  current="$(kc -n "$NS" get secret "$1" -o "go-template={{index .data \"$2\"}}" 2>/dev/null || true)"
  if [ -n "$current" ] && [ "$current" != "<no value>" ]; then
    printf '%s' "$current" | openssl base64 -d -A
    return
  fi
  _stack_secret_value "$3"
}

require_tools() {
  for tool in "$ENGINE" kind kubectl helm python3; do
    command -v "$tool" >/dev/null 2>&1 || die "$tool is not on PATH"
  done
}

# ── up ───────────────────────────────────────────────────────────────────────

ensure_cluster() {
  if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
    note "cluster ${CLUSTER} already exists"
  else
    say "Creating the kind cluster (${ENGINE} provider)"
    kind create cluster --name "$CLUSTER" --wait 180s
  fi
}

have_image() { "$ENGINE" image inspect "$1" >/dev/null 2>&1; }

build_images() {
  say "Building the application images with ${ENGINE}"
  if have_image "$HOST_IMAGE"; then
    note "$HOST_IMAGE present"
  else
    note "building $HOST_IMAGE"
    "$ENGINE" build -f "${REPO_ROOT}/services/elitea-subapp-host/Containerfile" \
      -t "$HOST_IMAGE" "$REPO_ROOT"
  fi
  if have_image "$MAIN_IMAGE"; then
    note "$MAIN_IMAGE present"
  else
    note "building $MAIN_IMAGE"
    # `e2e` is byte-identical to the shipping `final` stage and builds the
    # admin SPA from apps/elitea-web, so no admin-ui submodule is needed.
    "$ENGINE" build -f "${REPO_ROOT}/services/elitea-main/Containerfile" --target e2e \
      -t "$MAIN_IMAGE" "$REPO_ROOT"
  fi
  local image containerfile
  for image in "$ENGINE_IMAGE" "$INVENTORY_ENGINE_IMAGE" "$VECTOR_IMAGE"; do
    case "$image" in
      "$ENGINE_IMAGE") containerfile=services/elitea-deepwiki-engine/Containerfile ;;
      "$INVENTORY_ENGINE_IMAGE") containerfile=services/elitea-inventory-engine/Containerfile ;;
      *) containerfile=services/elitea-vector/Containerfile ;;
    esac
    if have_image "$image"; then
      note "$image present"
    else
      note "building $image"
      "$ENGINE" build -f "${REPO_ROOT}/${containerfile}" -t "$image" "$REPO_ROOT"
    fi
  done
}

# Third-party images are pulled once to the HOST and side-loaded, so a repeated
# `up` needs no registry at all.
INFRA_IMAGES=(
  docker.io/library/postgres:18
  docker.io/rustfs/rustfs:latest
  rustfs/rc:latest
  # The bundled Qdrant (qdrant.image, useUnprivilegedImage). Moves with the
  # tag in values.yaml.
  docker.io/qdrant/qdrant:v1.19.2-unprivileged
)

load_images() {
  say "Loading images into the kind node"
  # What the node already has. Asked ONCE: each side-load is a full
  # engine `save` plus a containerd import, and the three third-party images
  # alone are ~1.4 GB — re-doing that on every `up` cost more than everything
  # else in this script put together. Set KIND_FORCE_LOAD=1 after rebuilding
  # an image under a tag the node already carries.
  local present=""
  if [ "${KIND_FORCE_LOAD:-0}" != "1" ]; then
    present="$("$ENGINE" exec "${CLUSTER}-control-plane" crictl images -o json 2>/dev/null \
      | python3 -c 'import json,sys
try:
    for image in json.load(sys.stdin).get("images", []):
        for tag in image.get("repoTags", []):
            print(tag)
except Exception:
    pass' || true)"
  fi
  local archive
  # An explicit template: BSD mktemp reads `-t X` as a prefix, GNU as a
  # template, and this repository has been bitten by that difference.
  archive="$(mktemp "${TMPDIR:-/tmp}/elitea-kind-XXXXXX.tar")"
  for image in "$MAIN_IMAGE" "$HOST_IMAGE" "$ENGINE_IMAGE" "$INVENTORY_ENGINE_IMAGE" \
      "$VECTOR_IMAGE" "${INFRA_IMAGES[@]}"; do
    if printf '%s\n' "$present" | grep -qxF "$image"; then
      note "$image already in the node"
      continue
    fi
    if ! have_image "$image"; then
      note "pulling $image"
      "$ENGINE" pull "$image" >/dev/null
    fi
    note "loading $image"
    if [ "$ENGINE" = "docker" ]; then
      # Streams from the daemon into the node: no second copy on disk.
      if ! kind load docker-image "$image" --name "$CLUSTER" >/dev/null; then
        # kind imports with `ctr images import --all-platforms`, which fails
        # ("content digest ... not found") for a multi-arch image whose
        # other-platform blobs the daemon never pulled. Import the host
        # platform only, from a plain save.
        note "retrying $image as a single-platform import"
        "$ENGINE" save -o "$archive" "$image"
        "$ENGINE" exec --privileged -i "${CLUSTER}-control-plane" \
          ctr --namespace=k8s.io images import --digests --snapshotter=overlayfs - \
          < "$archive" >/dev/null
      fi
    else
      # `kind load docker-image` shells out to docker; under podman the
      # archive route is the one that works.
      podman save --format docker-archive -o "$archive" "$image"
      kind load image-archive "$archive" --name "$CLUSTER" >/dev/null
    fi
  done
  rm -f "$archive"
}

install_cert_manager() {
  say "Installing cert-manager ${CERT_MANAGER_VERSION}"
  if kc get deployment -n cert-manager cert-manager >/dev/null 2>&1; then
    note "already installed"
  else
    helm --kube-context "kind-${CLUSTER}" upgrade --install cert-manager cert-manager \
      --repo https://charts.jetstack.io \
      --version "$CERT_MANAGER_VERSION" \
      --namespace cert-manager --create-namespace \
      --set crds.enabled=true \
      --wait --timeout 10m
  fi
  kc wait --for=condition=Available --timeout=300s \
    -n cert-manager deployment/cert-manager deployment/cert-manager-webhook

  say "Creating the internal CA ClusterIssuer (elitea-internal-ca)"
  # The webhook can report Available a moment before it answers, and a refused
  # admission call here reads like a malformed manifest.
  local attempt
  for attempt in $(seq 1 30); do
    if kc apply -f "${SCRIPT_DIR}/manifests/ca-issuer.yaml" >/dev/null 2>&1; then break; fi
    [ "$attempt" -eq 30 ] && kc apply -f "${SCRIPT_DIR}/manifests/ca-issuer.yaml"
    sleep 2
  done
  kc wait --for=condition=Ready --timeout=120s clusterissuer/elitea-internal-ca

  say "Creating the runtime CA ClusterIssuer (elitea-runtime-ca)"
  # The CA elitea-main's platform listener verifies clients against, and the
  # one elitea-vector and Qdrant are issued from: gen-runtime-certs.sh's
  # runtime-ca, so the chart's Certificates and the hand-held runtime material
  # share one root. Like the internal CA, a ClusterIssuer's Secret lives in
  # cert-manager's namespace.
  bash "${REPO_ROOT}/deploy/scripts/gen-runtime-certs.sh"
  kc -n cert-manager create secret tls elitea-runtime-ca-tls \
    --cert="${RUNTIME_MATERIAL_DIR}/runtime-ca.crt" \
    --key="${RUNTIME_MATERIAL_DIR}/runtime-ca.key" \
    --dry-run=client -o yaml | kc apply -f -
  kc apply -f "${SCRIPT_DIR}/manifests/runtime-ca-issuer.yaml"
  kc wait --for=condition=Ready --timeout=120s clusterissuer/elitea-runtime-ca
}

# The production-authentication material. deploy/scripts/gen-runtime-certs.sh
# is the repository's own generator and is IDEMPOTENT — it exits without
# touching anything when the tree is present and its certificates are valid —
# so this reuses whatever a compose stack on this machine already minted.
ensure_runtime_material() {
  say "Preparing the runtime/auth material"
  bash "${REPO_ROOT}/deploy/scripts/gen-runtime-certs.sh"
  local file
  for file in auth-attempt-key auth-pat-signing-key auth-form-users.json; do
    [ -f "${RUNTIME_MATERIAL_DIR}/${file}" ] || die "missing material: ${RUNTIME_MATERIAL_DIR}/${file}"
  done

  # A cluster made before the runtime Redis was removed still holds its
  # material Secret. Nothing renders a reader for it any more.
  kc -n "$NS" delete secret elitea-runtime-redis-material --ignore-not-found >/dev/null

  # The runtime plane's material (#1359 U5): the platform listener's keypair,
  # the command-signing keys and the runtime CA, the nine files
  # values-standalone.yaml lists.
  local runtime_args=() name
  for name in runtime-ca.crt command-signing-key.pem command-signing-keyring.json \
      control-server.crt control-server.key output-server.crt output-server.key \
      content-server.crt content-server.key; do
    [ -f "${RUNTIME_MATERIAL_DIR}/${name}" ] || die "missing material: ${RUNTIME_MATERIAL_DIR}/${name}"
    runtime_args+=("--from-file=${RUNTIME_MATERIAL_DIR}/${name}")
  done
  kc -n "$NS" create secret generic elitea-runtime-material "${runtime_args[@]}" \
    --dry-run=client -o yaml | kc apply -f -
  # The provider pod reads ONLY runtime-ca.crt from the worker's material
  # Secret (worker.materialSecretName). No worker runs here, so the Secret
  # holds that one key and nothing a worker would need.
  kc -n "$NS" create secret generic elitea-worker-material \
    --from-file="${RUNTIME_MATERIAL_DIR}/runtime-ca.crt" \
    --dry-run=client -o yaml | kc apply -f -
  # No callback client Secret: the chart issues elitea-deepwiki-callback-client
  # and elitea-inventory-callback-client from the elitea-runtime-ca issuer
  # (cert-manager takes over the hand-made Secret a pre-S10 cluster holds).

  # The three files internal/authcomposition/material.go opens. Their names are
  # the contract: the chart derives every path in the auth document from them.
  # The Form sign-in state is in PostgreSQL, so the plane needs no store of
  # its own.
  kc -n "$NS" create secret generic elitea-main-auth-material \
    --from-file="${RUNTIME_MATERIAL_DIR}/auth-attempt-key" \
    --from-file="${RUNTIME_MATERIAL_DIR}/auth-pat-signing-key" \
    --from-file="${RUNTIME_MATERIAL_DIR}/auth-form-users.json" \
    --dry-run=client -o yaml | kc apply -f -
}

install_infra() {
  say "Installing PostgreSQL, the object store and the OIDC provider"
  kc create namespace "$NS" --dry-run=client -o yaml | kc apply -f -
  kc apply -f "${SCRIPT_DIR}/manifests/infra.yaml"

  ensure_runtime_material

  # The secrets the chart names. They are the operator's, not the chart's.
  kc -n "$NS" create secret generic elitea-db \
    --from-literal=database-url='postgres://elitea:elitea@postgres:5432/elitea?sslmode=disable' \
    --dry-run=client -o yaml | kc apply -f -
  # Signs the X-Elitea-* identity headers the provider verifies. One value,
  # both sides: the chart hands this same Secret to elitea-main and to the
  # provider pod.
  kc -n "$NS" create secret generic elitea-deepwiki-secrets \
    --from-literal=identity-secret="$(kind_secret elitea-deepwiki-secrets identity-secret b64)" \
    --dry-run=client -o yaml | kc apply -f -
  kc -n "$NS" create secret generic elitea-inventory-secrets \
    --from-literal=identity-secret="$(kind_secret elitea-inventory-secrets identity-secret b64)" \
    --dry-run=client -o yaml | kc apply -f -
  # The bundled Qdrant's API key: Qdrant reads it, and elitea-vector, its only
  # client, presents it (vector.qdrant.apiKeySecret).
  kc -n "$NS" create secret generic elitea-qdrant-api \
    --from-literal=api-key='kind-qdrant-api-key' \
    --dry-run=client -o yaml | kc apply -f -
  # Non-optional in the chart even with llmGateway.enabled=false.
  kc -n "$NS" create secret generic elitea-main-llm-gateway-secrets \
    --from-literal=gateway-identity-secret="$(kind_secret elitea-main-llm-gateway-secrets gateway-identity-secret b64)" \
    --dry-run=client -o yaml | kc apply -f -
  # The vault master key (elitea-main reads the gateway's reference by
  # default) and the token key. elitea-main refuses the unwrapped opt-out next
  # to the Form authentication this stack runs (#2958), so the cluster has a
  # real key; seed() wraps the seeded vault keys with it.
  kc -n "$NS" create secret generic elitea-llm-gateway-secrets \
    --from-literal=secrets-master-key="$(kind_secret elitea-llm-gateway-secrets secrets-master-key fernet)" \
    --dry-run=client -o yaml | kc apply -f -
  kc -n "$NS" create secret generic elitea-main-app-secrets \
    --from-literal=application-secret-key="$(kind_secret elitea-main-app-secrets application-secret-key b64)" \
    --dry-run=client -o yaml | kc apply -f -
  kc -n "$NS" create secret generic elitea-main-storage-secrets \
    --from-literal=s3-access-key='elitea' \
    --from-literal=s3-secret-key='elitea-dev-secret' \
    --dry-run=client -o yaml | kc apply -f -

  kc -n "$NS" rollout status deployment/postgres --timeout=300s
  kc -n "$NS" rollout status deployment/rustfs --timeout=300s

  say "Creating the artifact bucket"
  # THE BUCKET MUST EXIST BEFORE elitea-main STARTS: its boot step
  # configureObjectStoreRetentionLifecycle has no tolerance for a missing
  # bucket, and it is the Deployment that crash-loops, after the install
  # already looked green (values.yaml says this at length).
  #
  # The job waits for the SERVICE address, up to a minute. The rollout above
  # proves the pod, but the node routes the Service to a new pod a moment
  # later and refuses connections until then. A failed first pod stays behind
  # and fails check 1 of `verify`.
  kc -n "$NS" delete job rustfs-bucket-init --ignore-not-found >/dev/null
  kc -n "$NS" create job rustfs-bucket-init --image=rustfs/rc:latest \
    --dry-run=client -o json -- sh -c \
    'n=0; until rc alias set rustfs http://rustfs:9000 elitea elitea-dev-secret && rc mb --ignore-existing rustfs/elitea-artifacts; do n=$((n + 1)); [ "$n" -lt 30 ] || exit 1; sleep 2; done' \
    | python3 -c 'import json,sys; j=json.load(sys.stdin); j["spec"]["template"]["spec"]["containers"][0]["imagePullPolicy"]="IfNotPresent"; j["spec"]["backoffLimit"]=6; print(json.dumps(j))' \
    | kc apply -f -
  kc -n "$NS" wait --for=condition=complete --timeout=180s job/rustfs-bucket-init
}

# ONE chart: NATS JetStream and its bootstrap Job are part of the release
# (nats.enabled, the default), exactly as the published chart installs.
#
# No --wait. The bootstrap is a post-install hook (it needs the NATS server,
# a resource of this same release), and --wait would hold it until every pod
# is Ready — while elitea-main is not Ready until the bootstrap has created
# the command-bus streams it binds. Helm still blocks on the pre-install
# migration hooks and on the post-install bootstrap Job; the rollout wait
# below then covers the workloads, which restart until the streams exist.
install_chart() {
  say "Installing the chart (NATS, Qdrant, elitea-main, elitea-vector, DeepWiki, Inventory)"
  # From a clone the chart's dependencies are built from Chart.lock first;
  # the published OCI chart carries them.
  bash "${REPO_ROOT}/deploy/helm/elitea/build-deps.sh" >/dev/null
  # KIND_CHART=source (the default) installs the chart directory as it is in
  # git, which is what Argo CD and a clone install. KIND_CHART=packed installs
  # the copy that publish.yml publishes, the same chart without the Go template
  # comments of its templates (scripts/ci/pack-chart.mjs), so that CI installs
  # what users install. helm-install-smoke.yml does the second.
  local chart="${REPO_ROOT}/deploy/helm/elitea"
  case "${KIND_CHART:-source}" in
    source) note "installing the chart from the source directory" ;;
    packed)
      command -v node >/dev/null 2>&1 || die "KIND_CHART=packed needs node on PATH"
      local packed
      packed="$(mktemp -d)"
      node "${REPO_ROOT}/scripts/ci/pack-chart.mjs" "$chart" "$packed" | sed 's/^/    /'
      chart="${packed}/elitea"
      note "installing the packed chart (the published copy, no template comments)"
      ;;
    *) die "KIND_CHART is '${KIND_CHART}': use source or packed" ;;
  esac
  helm --kube-context "kind-${CLUSTER}" upgrade --install "$RELEASE" "$chart" \
    --namespace "$NS" \
    -f "${SCRIPT_DIR}/values-kind.yaml" \
    --set-string "main.env.ELITEA_AI_PROJECT_ID=${PUBLIC_PROJECT_ID}" \
    --timeout 15m
  kc -n "$NS" rollout status statefulset/elitea-nats --timeout=5m
  kc -n "$NS" rollout status statefulset/elitea-vectordb --timeout=5m
  local d
  for d in $(kc -n "$NS" get deploy -l "app.kubernetes.io/instance=${RELEASE}" -o name); do
    kc -n "$NS" rollout status "$d" --timeout=10m
  done
}

psql_exec() {
  local pod
  pod="$(kc -n "$NS" get pod -l app=postgres -o jsonpath='{.items[0].metadata.name}')"
  kc -n "$NS" exec -i "$pod" -- psql -v ON_ERROR_STOP=1 -U elitea -d elitea "$@"
}

# resolve_project_id: the id of the project the seed fills, by its name.
resolve_project_id() {
  [ -n "$PROJECT_ID" ] && return 0
  PROJECT_ID="$(psql_exec -tAc "$(test_default_project_query)" </dev/null | tr -d '[:space:]')"
  [ -n "$PROJECT_ID" ] || die "the upgrade has not recorded the first project of the install (project number 1 in elitea_audit.guid_number_map)"
}

seed() {
  say "Seeding the wiki toolkit, its repository credential, the bucket row and a PAT"
  # The prelude gives the seed pg_temp.e2e_guid and the id of the default project.
  cat "$SEED_PRELUDE" "${SCRIPT_DIR}/seed.sql" | psql_exec -q
  resolve_project_id
  # seed.sql writes the vault keys in the clear; wrap them with the cluster's
  # master key, the one elitea-main reads.
  SECRETS_MASTER_KEY="$(kind_secret elitea-llm-gateway-secrets secrets-master-key fernet)" \
    stack_wrap_seeded_vault_keys psql_exec
  note "seeded project ${PROJECT_ID}, toolkit ${TOOLKIT_ID}, code toolkit ${CODE_TOOLKIT_ID}"
}

cmd_up() {
  require_tools
  ensure_cluster
  build_images
  load_images
  install_cert_manager
  install_infra
  install_chart
  seed
  say "Up. Next: ${BASH_SOURCE[0]} verify"
}

# ── verify ───────────────────────────────────────────────────────────────────

mint_pat() {
  local id
  id="$(psql_exec -tAc "SELECT lookup_no FROM public.auth_core__token WHERE uuid = '${PAT_UUID}' AND secret_hash IS NOT NULL" </dev/null | tr -d '[:space:]')"
  [ -n "$id" ] || { echo "kind-stack: the seeded token row is missing" >&2; return 1; }
  printf 'elitea_pat_%s_%s' "$id" "$(printf '%s' "$PAT_SECRET" | openssl base64 -A | tr '+/' '-_' | tr -d '=')"
}

PF_PID=""
stop_port_forward() { [ -n "$PF_PID" ] && kill "$PF_PID" 2>/dev/null || true; }

start_port_forward() {
  local port="${1:-18080}"
  kc -n "$NS" port-forward svc/elitea-main "${port}:8080" >/tmp/elitea-kind-pf.log 2>&1 &
  PF_PID=$!
  trap stop_port_forward EXIT
  local attempt
  for attempt in $(seq 1 40); do
    if curl -fsS "http://127.0.0.1:${port}/healthz" >/dev/null 2>&1 \
       || curl -sS -o /dev/null "http://127.0.0.1:${port}/" 2>/dev/null; then
      return 0
    fi
    sleep 0.5
  done
  cat /tmp/elitea-kind-pf.log >&2
  die "the port-forward to elitea-main never answered"
}

cmd_verify() {
  require_tools
  resolve_project_id
  local failures=0
  fail() { printf '\033[31mFAIL\033[0m: %s\n' "$*" >&2; failures=$((failures + 1)); }
  pass() { printf '\033[32mok\033[0m   %s\n' "$*"; }

  # ── 1. every pod Ready ─────────────────────────────────────────────────────
  say "1. every pod is Ready"
  local not_ready
  # Jobs run to completion and their pods are Succeeded, not Ready — reading
  # them as failures would make a correct stack fail this check forever.
  not_ready="$(kc -n "$NS" get pods \
      -o jsonpath='{range .items[?(@.status.phase!="Succeeded")]}{.metadata.name}{" "}{range .status.conditions[?(@.type=="Ready")]}{.status}{end}{"\n"}{end}' \
      | awk 'NF && $2 != "True" {print $1}')"
  if [ -n "$not_ready" ]; then
    kc -n "$NS" get pods
    fail "not Ready: $(echo "$not_ready" | tr '\n' ' ')"
  else
    kc -n "$NS" get pods --no-headers | awk '{print "   " $0}'
    pass "all pods in namespace ${NS} are Ready"
  fi

  # ── 2. the provider pod is the two-container shape ─────────────────────────
  say "2. the provider pod runs the host AND the engine sidecar"
  local containers
  # The migrate Job's pod carries the same name label, so the component is
  # excluded: with it included the selector's first item is whichever pod the
  # API returns first, and a green run would be luck.
  # The engine is a NATIVE sidecar: an init container with restartPolicy
  # Always, so the kubelet stops it only after the host has exited. Its
  # status must say it is running beside the host, not that it completed.
  local engine_policy engine_running
  containers="$(kc -n "$NS" get pod -l 'app.kubernetes.io/name=elitea-deepwiki,app.kubernetes.io/component!=deepwiki-migrate' \
      -o jsonpath='{.items[0].spec.containers[*].name} {.items[0].spec.initContainers[*].name}')"
  engine_policy="$(kc -n "$NS" get pod -l 'app.kubernetes.io/name=elitea-deepwiki,app.kubernetes.io/component!=deepwiki-migrate' \
      -o jsonpath='{.items[0].spec.initContainers[?(@.name=="engine")].restartPolicy}')"
  engine_running="$(kc -n "$NS" get pod -l 'app.kubernetes.io/name=elitea-deepwiki,app.kubernetes.io/component!=deepwiki-migrate' \
      -o jsonpath='{.items[0].status.initContainerStatuses[?(@.name=="engine")].state.running.startedAt}')"
  if [ "$containers" != "elitea-deepwiki engine" ] || [ "$engine_policy" != "Always" ] || [ -z "$engine_running" ]; then
    fail "the provider pod's containers are '${containers}' (engine restartPolicy '${engine_policy}', running since '${engine_running}'); expected 'elitea-deepwiki engine' with the engine a running native sidecar"
  else
    kc -n "$NS" get pod -l 'app.kubernetes.io/name=elitea-deepwiki,app.kubernetes.io/component!=deepwiki-migrate' \
      -o jsonpath='{range .items[0].spec.containers[*]}   {.name}{"\t"}{.image}{"\n"}{end}{range .items[0].spec.initContainers[*]}   {.name}{"\t"}{.image} (native sidecar){"\n"}{end}'
    pass "containers: ${containers} (the engine is a running native sidecar)"
  fi
  local host_runner engine_runner
  host_runner="$(kc -n "$NS" get pod -l 'app.kubernetes.io/name=elitea-deepwiki,app.kubernetes.io/component!=deepwiki-migrate' \
      -o jsonpath='{.items[0].spec.containers[0].env[?(@.name=="ELITEA_DEEPWIKI_RUNNER")].value}')"
  engine_runner="$(kc -n "$NS" get pod -l 'app.kubernetes.io/name=elitea-deepwiki,app.kubernetes.io/component!=deepwiki-migrate' \
      -o jsonpath='{.items[0].spec.initContainers[0].env[?(@.name=="ELITEA_DEEPWIKI_RUNNER")].value}')"
  if [ "$host_runner" != "native" ] || [ "$engine_runner" != "fixture" ]; then
    fail "runners are host=${host_runner} engine=${engine_runner}; expected native/fixture"
  else
    pass "runners: host=${host_runner} (reaches the sidecar over the socket), engine=${engine_runner}"
  fi

  # ── 3. the facade registered the provider ──────────────────────────────────
  say "3. the facade registered the provider with the admission plane"
  # Polled, bounded: the registrar probes on its own schedule (retrying a
  # provider that is not up yet every few seconds), so a single read right
  # after rollout can race a provider that started after elitea-main.
  local registration="" attempt
  # The registrar reads the public project the seed creates, and ticks once a
  # minute: the first tick after the install can run before the seed.
  for attempt in $(seq 1 90); do
    registration="$(psql_exec -tAc "
        SELECT o.provider_id || ' healthy=' || p.healthy::text
        FROM provider_hub.provider_origin_registration o
        JOIN provider_hub.provider_health_projection p USING (project_id, provider_id)
        WHERE o.provider_id = 'wikis'" 2>&1 | tr -d '\r' | sed '/^$/d')"
    [ "$registration" = "wikis healthy=true" ] && break
    sleep 2
  done
  if [ "$registration" != "wikis healthy=true" ]; then
    fail "provider_hub reports '${registration:-<nothing>}'; expected 'wikis healthy=true'"
  else
    note "$registration"
    pass "provider_hub: the facade registered 'wikis' and its health probe answered"
  fi

  # ── 4. a fixture generation completes through the facade ───────────────────
  say "4. a generation runs through the facade and its pages land in the bucket"
  local port=18080
  start_port_forward "$port"
  local base="http://127.0.0.1:${port}"
  local token; token="$(mint_pat)"
  local auth="Authorization: Bearer ${token}"

  local body http invocation
  body="$(curl -sS -o /tmp/elitea-kind-invoke.json -w '%{http_code}' \
    -X POST "${base}/api/v2/deepwiki/tools/${PROJECT_ID}/wikis/generate_wiki/invoke" \
    -H "$auth" -H 'Content-Type: application/json' \
    -d "{\"configuration\":{\"parameters\":{\"repository\":\"acme/e2e-generated\",\"branch\":\"main\",\"llm_model\":\"gpt-4o-mini\",\"code_toolkit\":\"${CODE_TOOLKIT_ID}\"}},\"parameters\":{\"query\":\"GO\",\"planner_type\":\"cluster\",\"exclude_tests\":true}}")"
  http="$body"
  if [ "$http" != "200" ] && [ "$http" != "202" ]; then
    cat /tmp/elitea-kind-invoke.json >&2; echo >&2
    fail "invoke answered HTTP ${http}"
  else
    invocation="$(python3 -c 'import json,sys; print(json.load(open("/tmp/elitea-kind-invoke.json")).get("invocation_id",""))')"
    if [ -z "$invocation" ]; then
      cat /tmp/elitea-kind-invoke.json >&2; echo >&2
      fail "invoke answered ${http} with no invocation_id"
    else
      pass "invoke accepted: invocation_id=${invocation}"

      local status="" attempt
      for attempt in $(seq 1 120); do
        curl -sS -o /tmp/elitea-kind-poll.json \
          -H "$auth" \
          "${base}/api/v2/deepwiki/invocations/${PROJECT_ID}/wikis/generate_wiki/${invocation}" >/dev/null || true
        status="$(python3 -c 'import json,sys
try: print(json.load(open("/tmp/elitea-kind-poll.json")).get("status",""))
except Exception: print("")')"
        case "$status" in
          Completed) break ;;
          Failed|Stopped|Error) break ;;
        esac
        sleep 2
      done
      if [ "$status" != "Completed" ]; then
        cat /tmp/elitea-kind-poll.json >&2; echo >&2
        fail "the invocation settled as '${status:-<no status>}', not Completed"
      else
        pass "the invocation reached Completed"
      fi

      local keys
      curl -sS -o /tmp/elitea-kind-objects.json -H "$auth" \
        "${base}/api/v2/artifacts/objects/${PROJECT_ID}/${BUCKET}?prefix=$(python3 -c 'import urllib.parse,sys;print(urllib.parse.quote(sys.argv[1]))' "${WIKI_ID}/")&limit=200" >/dev/null
      keys="$(python3 -c 'import json
b = json.load(open("/tmp/elitea-kind-objects.json"))
for o in (b.get("items") or b.get("objects") or []):
    print(o.get("key",""))' 2>/dev/null || true)"
      echo "$keys" | sed '/^$/d' | sed 's/^/   /'
      local manifests pages
      manifests="$(echo "$keys" | grep -c 'wiki_manifest' || true)"
      pages="$(echo "$keys" | grep -c 'wiki_pages/' || true)"
      if [ "$manifests" -lt 1 ] || [ "$pages" -lt 1 ]; then
        cat /tmp/elitea-kind-objects.json >&2; echo >&2
        fail "the bucket holds ${manifests} manifest(s) and ${pages} page(s) under ${WIKI_ID}/"
      else
        pass "${manifests} manifest and ${pages} pages landed under ${WIKI_ID}/"
      fi
    fi
  fi
  stop_port_forward

  # ── 5. the bundled KEDA scales DeepWiki and Inventory (S11) ────────────────
  say "5. the ScaledObjects created on the first install are Ready"
  # keda.enabled installs KEDA's CRDs in this same release, so on the FIRST
  # install the ScaledObject is a post-install hook (the CRDs did not exist
  # when Helm mapped the release). Ready=True means all of it worked: the
  # CRDs, the operator, the hook, and a postgresql scaler that connected with
  # the TriggerAuthentication's credential and ran its query. Polled: the
  # operator reconciles on its own schedule after it starts.
  # Inventory's postgresql trigger reads inventory_graph.invocations: Ready
  # also proves the host's invocation tables exist (engine migration 0009).
  local so_ready="" so_hpa="" so
  for so in elitea-deepwiki elitea-inventory; do
    so_ready=""
    for attempt in $(seq 1 60); do
      so_ready="$(kc -n "$NS" get scaledobject "$so" \
          -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)"
      [ "$so_ready" = "True" ] && break
      sleep 3
    done
    if [ "$so_ready" != "True" ]; then
      kc -n "$NS" get scaledobject -o wide >&2 || true
      kc -n "$NS" describe scaledobject "$so" >&2 || true
      fail "ScaledObject ${so} is Ready='${so_ready:-<absent>}', not True"
    else
      pass "ScaledObject ${so} is Ready=True (bundled KEDA, postgresql trigger)"
    fi
    # KEDA drives the Deployment through an HPA it owns; the chart rendered
    # no replicas: field, so nothing fights it.
    so_hpa="$(kc -n "$NS" get hpa "keda-hpa-${so}" -o jsonpath='{.spec.scaleTargetRef.name}' 2>/dev/null || true)"
    if [ "$so_hpa" != "$so" ]; then
      fail "KEDA's HPA keda-hpa-${so} targets '${so_hpa:-<absent>}', not ${so}"
    else
      pass "KEDA's HPA keda-hpa-${so} scales ${so}"
    fi
  done

  # ── 6. helm uninstall with the bundled KEDA does not hang ──────────────────
  # The LAST check: it removes the release. The pre-delete hook
  # (templates/keda-cleanup.yaml) deletes the ScaledObjects and waits for
  # KEDA's operator to run their finalizers BEFORE Helm deletes the
  # operator and its CRDs. Without it the CRDs (and the namespace) stay in
  # Terminating. Proof: the uninstall returns, no ScaledObject is left, and
  # the scaledobjects CRD is gone, not Terminating.
  say "6. helm uninstall removes the ScaledObjects first, and KEDA's CRDs go"
  if helm --kube-context "kind-${CLUSTER}" -n "$NS" uninstall "$RELEASE" --timeout 5m; then
    pass "helm uninstall returned"
  else
    fail "helm uninstall failed or timed out"
  fi
  local left="" crd=""
  for attempt in $(seq 1 40); do
    crd="$(kc get crd scaledobjects.keda.sh -o jsonpath='{.metadata.deletionTimestamp}{"|"}{.metadata.name}' 2>/dev/null || true)"
    [ -z "$crd" ] && break
    sleep 3
  done
  left="$(kc -n "$NS" get scaledobjects.keda.sh -o name 2>/dev/null || true)"
  if [ -n "$left" ]; then
    fail "ScaledObjects left after the uninstall: ${left}"
  else
    pass "no ScaledObject is left in ${NS}"
  fi
  if [ -n "$crd" ]; then
    kc get crd scaledobjects.keda.sh -o yaml >&2 || true
    fail "the scaledobjects.keda.sh CRD is still there (${crd}): the uninstall left it Terminating"
  else
    pass "the scaledobjects.keda.sh CRD is gone"
  fi

  echo
  if [ "$failures" -ne 0 ]; then
    die "verify: ${failures} check(s) failed"
  fi
  say "verify: every check passed"
}

# ── down ─────────────────────────────────────────────────────────────────────

cmd_down() {
  say "Deleting the kind cluster ${CLUSTER}"
  kind delete cluster --name "$CLUSTER"
  note "the built images are left in ${ENGINE}; remove them with:"
  note "  ${ENGINE} rmi ${MAIN_IMAGE} ${HOST_IMAGE} ${ENGINE_IMAGE} ${INVENTORY_ENGINE_IMAGE} ${VECTOR_IMAGE}"
}

case "${1:-}" in
  up)     cmd_up ;;
  verify) cmd_verify ;;
  down)   cmd_down ;;
  seed)   require_tools; seed ;;
  *) cat >&2 <<USAGE
usage: $0 {up|verify|down}

  up      create the kind cluster, build and side-load the images, install
          cert-manager and the CA issuer, the infrastructure, NATS and its
          bootstrap, the chart, and seed the fixtures
  verify  prove: every pod Ready; the provider pod is the host + engine
          sidecar; the facade registered the provider; a fixture generation
          completes and its pages land in the artifact bucket; the bundled
          KEDA scales DeepWiki and Inventory; then `helm uninstall` (the
          last check, it removes the release) does not leave KEDA's CRDs
          in Terminating
  down    delete the cluster
USAGE
     exit 2 ;;
esac
