#!/usr/bin/env bash
# render-object-key-roots.sh — the chart refuses an incomplete provider block
# of the file encryption root (ADR-0063), and renders a complete one.
#
#   * with the default values nothing of the feature is set: the four provider
#     blocks are empty in the ConfigMap of elitea-main;
#   * ELITEA_OBJECT_ENCRYPTION_ROOT set to a provider whose variables are
#     missing fails the render, as does any variable of a provider set without
#     the one it needs, and a root that is not a provider;
#   * a complete block of each provider renders, and the value reaches the
#     ConfigMap.
#
# Usage: deploy/helm/tests/render-object-key-roots.sh
# Needs: helm, yq. No cluster, no network.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
ONLY_MAIN=(-f "$REPO/deploy/helm/tests/fixtures/features-off.yaml"
  --set web.enabled=false --set scheduler.enabled=false --set llmGateway.enabled=false
  --set otelCollector.enabled=false --set worker.enabled=false
  --set networkPolicies.main.noExternalIngress=true)
P=main.env.ELITEA_OBJECT_ENCRYPTION_

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

for tool in helm yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-object-key-roots.sh needs $tool on PATH" >&2; exit 2; }
done

render() { helm template elitea "$CHART" "${ONLY_MAIN[@]}" "$@" 2>&1; }

main_config() { # the ConfigMap data of elitea-main, from a render on stdin
  yq eval-all 'select(.kind == "ConfigMap" and .metadata.name == "elitea-main-config") | .data | to_entries | .[] | select(.key | test("^ELITEA_OBJECT_ENCRYPTION_")) | .key + "=" + .value'
}

# Default: nothing is set.
out="$(render)" || { fail "the default values do not render: $out"; out=""; }
all_vars="$(printf '%s\n' "$out" | main_config)"
set_vars="$(printf '%s\n' "$all_vars" | awk -F= 'NF > 0 && $2 != ""' || true)"
if [ "$(printf '%s\n' "$all_vars" | grep -c '^ELITEA_OBJECT_ENCRYPTION_')" -ge 15 ] && [ -z "$set_vars" ]; then
  pass "the default values carry every provider variable, all empty"
else fail "the default values set: $set_vars"; fi

refuses() { # name, then helm args
  local name="$1"; shift
  if out="$(render "$@")"; then fail "$name was rendered"; else pass "$name is refused"; fi
}
renders() { # name, expected key=value, then helm args
  local name="$1" want="$2"; shift 2
  if ! out="$(render "$@")"; then fail "$name does not render: $out"; return; fi
  # Into a variable first: grep -q ends early and pipefail would count the SIGPIPE.
  local vars; vars="$(printf '%s\n' "$out" | main_config)"
  if printf '%s\n' "$vars" | grep -qxF "$want"; then pass "$name renders"; else fail "$name lacks $want"; fi
}

refuses "root transit without a role" --set "${P}ROOT=transit"
refuses "root awskms without a key" --set "${P}ROOT=awskms"
refuses "root gcpkms without a key" --set "${P}ROOT=gcpkms"
refuses "root azurekv without a key" --set "${P}ROOT=azurekv"
refuses "a root that is not a provider" --set "${P}ROOT=kms"
refuses "a transit address without a role" --set "${P}TRANSIT_ADDR=https://openbao.example.test:8200"
# The block is complete only with the address, the CA, the login method and mount,
# the token file and the role: each from its own variable or the credential
# store's ELITEA_SECRETSTORE_VAULT_* one.
refuses "root transit with only a role" --set "${P}ROOT=transit" --set "${P}TRANSIT_ROLE=elitea-object-store"
transit_value() {
  case "$1" in
    ADDR) echo "https://openbao.example.test:8200" ;;
    CA_FILE) echo "/etc/elitea/openbao-ca.pem" ;;
    AUTH_METHOD) echo "jwt" ;;
    AUTH_MOUNT) echo "jwt" ;;
    TOKEN_FILE) echo "/var/run/secrets/elitea/token" ;;
  esac
}
TRANSIT_PARTS="ADDR CA_FILE AUTH_METHOD AUTH_MOUNT TOKEN_FILE"
for missing in $TRANSIT_PARTS; do
  args=(--set "${P}ROOT=transit" --set "${P}TRANSIT_ROLE=elitea-object-store")
  for have in $TRANSIT_PARTS; do
    [ "$have" = "$missing" ] || args+=(--set "${P}TRANSIT_${have}=$(transit_value "$have")")
  done
  refuses "root transit without ${missing}" "${args[@]}"
done
refuses "an aws endpoint without a key" --set "${P}AWSKMS_ENDPOINT=https://kms.example.test"
refuses "a gcp endpoint without a key" --set "${P}GCPKMS_ENDPOINT=https://kms.example.test"
refuses "an azure scope without a key" --set "${P}AZUREKV_SCOPE=https://vault.azure.net/.default"

renders "ring" "ELITEA_OBJECT_ENCRYPTION_ROOT=ring" --set "${P}ROOT=ring"
full=(--set "${P}ROOT=transit" --set "${P}TRANSIT_ROLE=elitea-object-store")
for part in $TRANSIT_PARTS; do full+=(--set "${P}TRANSIT_${part}=$(transit_value "$part")"); done
renders "transit" "ELITEA_OBJECT_ENCRYPTION_TRANSIT_ROLE=elitea-object-store" "${full[@]}"
# The connection may come from the credential store's variables instead.
V=main.env.ELITEA_SECRETSTORE_VAULT_
shared=(--set "${P}ROOT=transit" --set "${P}TRANSIT_ROLE=elitea-object-store")
for part in $TRANSIT_PARTS; do shared+=(--set "${V}${part}=$(transit_value "$part")"); done
renders "transit with the credential store's connection" "ELITEA_OBJECT_ENCRYPTION_TRANSIT_ROLE=elitea-object-store" "${shared[@]}"
renders "awskms" "ELITEA_OBJECT_ENCRYPTION_AWSKMS_KEY_ID=arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab" \
  --set "${P}ROOT=awskms" --set "${P}AWSKMS_KEY_ID=arn:aws:kms:eu-west-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"
renders "gcpkms" "ELITEA_OBJECT_ENCRYPTION_GCPKMS_KEY=projects/p/locations/l/keyRings/r/cryptoKeys/k" \
  --set "${P}ROOT=gcpkms" --set "${P}GCPKMS_KEY=projects/p/locations/l/keyRings/r/cryptoKeys/k"
renders "azurekv" "ELITEA_OBJECT_ENCRYPTION_AZUREKV_KEY_ID=https://kv.vault.azure.net/keys/k/0698c2156c1a4e1da5b6bab6f6422fd6" \
  --set "${P}ROOT=azurekv" --set "${P}AZUREKV_KEY_ID=https://kv.vault.azure.net/keys/k/0698c2156c1a4e1da5b6bab6f6422fd6"
# A destination provider may be set while the ring is still the root: that is the move.
renders "a second provider while the ring is the root" "ELITEA_OBJECT_ENCRYPTION_AWSKMS_KEY_ID=arn:aws:kms:eu-west-1:111122223333:alias/elitea" \
  --set "${P}AWSKMS_KEY_ID=arn:aws:kms:eu-west-1:111122223333:alias/elitea"

# A private endpoint is reached by naming its range; the setting reaches the pod.
renders "the egress allowlist" "ELITEA_OBJECT_ENCRYPTION_EGRESS_ALLOWLIST=10.20.0.0/16" \
  --set "${P}EGRESS_ALLOWLIST=10.20.0.0/16"

if [ "$failures" -gt 0 ]; then echo "$failures failure(s)" >&2; exit 1; fi
echo "all checks passed"
