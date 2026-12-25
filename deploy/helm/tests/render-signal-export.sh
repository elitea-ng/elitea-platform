#!/usr/bin/env bash
# render-signal-export.sh — the two chart values of the security signal
# export (ADR-0058 E0.8b, #2633).
#
#   main.securitySignals.exportEnabled -> ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED,
#     the whole-feature gate: default true (E0.9b #2634), rendered unless a
#     main.env entry of the same name sets it.
#   main.securitySignals.securityContact ->
#     ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT (E0.15b #2641): default empty,
#     always rendered; an address that is not one is refused by the schema.
#   main.auditExport.signals.enabled -> ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED,
#     the environment sinks' own switch: UNSET by default and then rendered
#     as no entry at all (elitea-main tells unset from false: unset lets each
#     sink record decide, on for a fresh install and off after an upgrade);
#     true or false render the string.
#
# The unset case is tested on the shipped values, never with --set. Also:
# a main.env entry of either name and a non-boolean switch are refused, and
# two renders are byte-identical.
#
# Usage: deploy/helm/tests/render-signal-export.sh
# Needs: helm, yq. Run deploy/helm/elitea/build-deps.sh first.
set -euo pipefail

TESTS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$TESTS/../../.." && pwd)"
CHART="$REPO/deploy/helm/elitea"
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

for tool in "$HELM_BIN" yq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "render-signal-export.sh needs $tool on PATH" >&2; exit 2; }
done

BASE=(-n elitea -f "$TESTS/fixtures/features-off.yaml"
  --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1
  --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true)
render() { "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$CHART" "${BASE[@]}" "$@"; }

passed=0
fail() { echo "render-signal-export: FAIL: $*" >&2; exit 1; }
ok() { passed=$((passed + 1)); echo "  ok: $*"; }

# has_key NAME FILE: "true" when elitea-main's ConfigMap carries NAME.
has_key() { yq "select(.kind == \"ConfigMap\" and .metadata.name == \"elitea-main-config\") | .data | has(\"$1\")" "$2" | grep -vxE -- '---' | grep .; }
value() { yq "select(.kind == \"ConfigMap\" and .metadata.name == \"elitea-main-config\") | .data.$1" "$2" | grep -vxE -- '---' | grep .; }

# key_count NAME FILE: how often elitea-main's own ConfigMap renders NAME. The
# upgrade job's hook copy of that ConfigMap carries it once more, on purpose.
key_count() { yq 'select(.kind == "ConfigMap" and .metadata.name == "elitea-main-config")' "$2" | grep -c "^  $1:"; }

grep -q 'render-signal-export.sh' "$REPO/.github/workflows/helm-lint.yml" \
  || fail ".github/workflows/helm-lint.yml does not run render-signal-export.sh"
grep -q 'render-signal-export.sh' "$REPO/Taskfile.yml" \
  || fail "Taskfile.yml does not run render-signal-export.sh"
ok "the script is wired into helm-lint.yml and Taskfile.yml"

# The shipped values: the switch is unset, the gate true.
[ "$(yq '.main.auditExport.signals.enabled' "$CHART/values.yaml")" = null ] \
  || fail "values.yaml gives main.auditExport.signals.enabled a value; unset must stay unset"
render >"$TMP/default.yaml" 2>"$TMP/err" || { cat "$TMP/err" >&2; fail "the default render failed"; }
[ "$(has_key ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED "$TMP/default.yaml")" = false ] \
  || fail "unset main.auditExport.signals.enabled renders ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED"
if grep -q ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED "$TMP/default.yaml"; then
  fail "ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED appears somewhere in the default render"
fi
ok "unset main.auditExport.signals.enabled renders no ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED"
[ "$(value ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED "$TMP/default.yaml")" = true ] \
  || fail "main.securitySignals.exportEnabled does not default to true"
ok "main.securitySignals.exportEnabled defaults to true and renders ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED"
[ "$(has_key ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT "$TMP/default.yaml")" = true ] \
  && [ -z "$(yq 'select(.kind == "ConfigMap" and .metadata.name == "elitea-main-config") | .data.ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT' "$TMP/default.yaml" | grep -vxE -- '---' | grep -v '^$' || true)" ] \
  || fail "the security contact is not rendered empty by default"
ok "main.securitySignals.securityContact defaults to empty"
render --set-string main.securitySignals.securityContact=soc@example.test >"$TMP/contact.yaml"
[ "$(value ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT "$TMP/contact.yaml")" = soc@example.test ] \
  || fail "the security contact is not rendered"
ok "main.securitySignals.securityContact renders ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT"

for v in true false; do
  render --set main.auditExport.signals.enabled=$v >"$TMP/$v.yaml"
  [ "$(value ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED "$TMP/$v.yaml")" = "$v" ] \
    || fail "main.auditExport.signals.enabled=$v renders '$(value ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED "$TMP/$v.yaml")'"
  [ "$(yq "select(.kind == \"ConfigMap\" and .metadata.name == \"elitea-main-config\") | .data.ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED | tag" "$TMP/$v.yaml" | grep -vxE -- '---' | grep .)" = '!!str' ] \
    || fail "main.auditExport.signals.enabled=$v is not rendered as a string"
done
ok "main.auditExport.signals.enabled true and false render the matching string"
render --set main.auditExport.signals.enabled=null >"$TMP/null.yaml"
[ "$(has_key ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED "$TMP/null.yaml")" = false ] || fail "null renders the switch"
ok "an explicit null is unset"

render --set main.securitySignals.exportEnabled=false >"$TMP/gate.yaml"
[ "$(value ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED "$TMP/gate.yaml")" = false ] || fail "exportEnabled=false does not render false"
ok "main.securitySignals.exportEnabled=false renders false"

refuses() { # refuses <what> <pattern> <args...>
  local what="$1" pattern="$2"; shift 2
  if render "$@" >/dev/null 2>"$TMP/refused.err"; then fail "the chart accepts $what"; fi
  grep -q -- "$pattern" "$TMP/refused.err" || { cat "$TMP/refused.err" >&2; fail "refusing $what does not name $pattern"; }
}
refuses "a main.env switch beside the value" "main.auditExport.signals.enabled" \
  --set main.auditExport.signals.enabled=true --set-string main.env.ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED=false
refuses "exportEnabled false beside a main.env gate that is not false" "main.securitySignals.exportEnabled" \
  --set main.securitySignals.exportEnabled=false --set-string main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED=true
refuses "a main.env security contact" "main.env.ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT" \
  --set-string main.env.ELITEA_SECURITY_SIGNALS_SECURITY_CONTACT=soc@example.test
refuses "a security contact that is not one address" "securityContact" \
  --set-string 'main.securitySignals.securityContact=Security <soc@example.test>'
refuses "a string switch" "signals" --set-string main.auditExport.signals.enabled=yes
refuses "an unknown key under signals" "bogus" --set main.auditExport.signals.bogus=true
ok "a main.env switch, a main.env gate overriding exportEnabled false, a main.env contact, a contact that is no address, a non-boolean switch and an unknown key are refused"

# The way the #2335 upgrade note set the gate before the chart key existed
# keeps working: a main.env entry alone is rendered once, with its value.
render --set-string main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED=true >"$TMP/env-gate.yaml"
[ "$(value ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED "$TMP/env-gate.yaml")" = true ] || fail "a main.env gate is not rendered"
[ "$(key_count ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED "$TMP/env-gate.yaml")" = 1 ] || fail "the gate is rendered twice"
ok "a main.env gate from before the chart key still works, rendered once"
# An upgrade that carries main.env false beside the new default true renders
# the main.env value once (main.env wins; no refusal breaks the upgrade).
render --set-string main.env.ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED=false >"$TMP/env-off.yaml"
[ "$(value ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED "$TMP/env-off.yaml")" = false ] || fail "a main.env false gate does not win"
[ "$(key_count ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED "$TMP/env-off.yaml")" = 1 ] || fail "the gate is rendered twice"
ok "a main.env false gate beside the default renders false once"

render >"$TMP/again.yaml"
cmp -s "$TMP/default.yaml" "$TMP/again.yaml" || fail "two renders differ"
ok "two renders are byte-identical"

echo "render-signal-export: $passed checks passed"
