#!/usr/bin/env bash
# render-security-signal-stream.sh — the gateway's security-signal stream
# GATEWAY_SECURITY_SIGNALS and its reconcile window (ADR-0058 section 4,
# story E1.2, #2343), on the rendered chart:
#
#   - the clamp: natsBootstrap.securitySignals.retentionDays empty renders a
#     168h max_age, 3 renders 72h, 10 renders 168h (min(7 days, value)), and
#     the SAME value reaches the bootstrap Job (NATS_SIGNALS_MAX_AGE) and
#     elitea-main (ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE);
#   - 0, a fraction and a word are refused at render time, naming the value;
#   - the bootstrap script creates the stream with discard NEW, file storage
#     and the clamped max_age, creates elitea-main's durable pull consumer, and
#     PRINTS the effective window on every run;
#   - the volume stream GATEWAY_SECURITY_SIGNALS_VOLUME (E1.20a, #2569): its
#     own max_age (default 24h) and byte limit, a max_age above the content
#     stream's clamped window or not in whole hours refused at render time;
#   - the chart renders twice to the same bytes.
#
# The permission table rows (exports, imports, grants and their mutations)
# are render-nats-security.sh's; the stream's behaviour on the rendered
# permission table is the secured Go tests' (libs/go/natsconn/natstest).
set -euo pipefail
FEATURES_OFF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/fixtures/features-off.yaml"
DIR="$(cd "$(dirname "$0")/../.." && pwd)"   # deploy/
HELM_BIN="${HELM:-helm}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

render() {
  "$HELM_BIN" template --api-versions cert-manager.io/v1 elitea "$DIR/helm/elitea" -n elitea -f "$FEATURES_OFF" \
    --set-string llmGateway.env.GATEWAY_SELF_LLM_ORIGINS=https://render-only.example.invalid/llm/v1 \
    --set-string llmGateway.egressPosture=public-unrestricted --set networkPolicies.main.noExternalIngress=true \
    "$@"
}

passed=0
fail() { echo "render-security-signal-stream: FAIL: $*" >&2; exit 1; }
ok() { passed=$((passed + 1)); echo "  ok: $*"; }

# job_value NAME FILE: the value of the bootstrap Job's env var NAME.
job_value() {
  awk -v name="$2" '$0 ~ "- name: "name"$" { getline; sub(/^ *value: */, ""); gsub(/"/, ""); print; exit }' "$1"
}
# main_value FILE: elitea-main's ConfigMap value.
main_value() {
  awk '/ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE:/ { v = $2; gsub(/"/, "", v); print v; exit }' "$1"
}

for case in ":168h" "3:72h" "10:168h" "7:168h" "1:24h"; do
  days="${case%%:*}" want="${case#*:}"
  if [ -z "$days" ]; then
    render > "$TMP/r.yaml"
  else
    render --set "natsBootstrap.securitySignals.retentionDays=$days" > "$TMP/r.yaml"
  fi
  job="$(job_value "$TMP/r.yaml" NATS_SIGNALS_MAX_AGE)"
  main="$(main_value "$TMP/r.yaml")"
  [ "$job" = "$want" ] || fail "retentionDays='${days}': bootstrap NATS_SIGNALS_MAX_AGE is '${job}', want ${want}"
  [ "$main" = "$want" ] || fail "retentionDays='${days}': elitea-main ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE is '${main}', want ${want}"
  ok "retentionDays='${days}' gives the stream and elitea-main the same max_age ${want}"
done

for bad in 0 2.5 week -3; do
  if render --set "natsBootstrap.securitySignals.retentionDays=$bad" > /dev/null 2> "$TMP/err"; then
    fail "retentionDays=${bad} rendered; it must be refused"
  fi
  grep -qF "natsBootstrap.securitySignals.retentionDays must be a whole number of days" "$TMP/err" \
    || fail "retentionDays=${bad} was refused for another reason: $(tail -1 "$TMP/err")"
  ok "retentionDays=${bad} is refused, naming the value"
done

BS="$DIR/helm/elitea/files/nats-bootstrap.sh"
block="$(awk '/ensure_stream GATEWAY_SECURITY_SIGNALS file/,/--no-deny-purge/' "$BS")"
[ -n "$block" ] || fail "the bootstrap does not create GATEWAY_SECURITY_SIGNALS"
for flag in '--subjects "gateway.security.signal.v1.*"' '--discard new' '--max-age "${SIGNALS_MAX_AGE}"' \
            '--max-bytes "${SIGNALS_MAX_BYTES}"' '--dupe-window "${SIGNALS_DUPE_WINDOW}"' '--max-msgs-per-subject=-1' \
            '--no-allow-rollup' '--no-deny-delete' '--no-deny-purge'; do
  grep -qF -- "$flag" <<<"$block" || fail "GATEWAY_SECURITY_SIGNALS is created without ${flag}"
done
grep -qF -- '--discard old' <<<"$block" && fail "GATEWAY_SECURITY_SIGNALS discards old messages"
ok "the bootstrap creates GATEWAY_SECURITY_SIGNALS with discard new, the clamped max_age, a byte limit and a duplicate window"
grep -qF 'ensure_pull_consumer GATEWAY_SECURITY_SIGNALS security-signal-ingest "gateway.security.signal.v1.*"' "$BS" \
  || fail "the bootstrap does not create elitea-main's security-signal-ingest pull consumer"
grep -qF 'assert_asset consumer GATEWAY_SECURITY_SIGNALS security-signal-ingest' "$BS" \
  || fail "the bootstrap does not verify the security-signal-ingest consumer"
ok "the bootstrap creates and verifies the security-signal-ingest durable pull consumer"
grep -qE '^ *log "GATEWAY_SECURITY_SIGNALS: effective max_age \(the security-signal reconcile window\) is \$\{SIGNALS_MAX_AGE\}' "$BS" \
  || fail "the bootstrap does not print the effective reconcile window"
ok "the bootstrap prints the effective reconcile window on every run"

# The volume stream (ADR-0058 E1.20a, #2569): its own max_age, never above
# the content stream's (elitea-main checks a signed signal's age on both
# streams against that one window), its own byte limit.
render > "$TMP/r.yaml"
[ "$(job_value "$TMP/r.yaml" NATS_SIGNALS_VOLUME_MAX_AGE)" = "24h" ] || fail "the volume stream's default max_age is not 24h"
[ "$(job_value "$TMP/r.yaml" NATS_SIGNALS_VOLUME_MAX_BYTES)" = "268435456" ] || fail "the volume stream's default max_bytes is not 256 MiB"
ok "the volume stream renders its own 24h max_age and 256 MiB limit by default"
render --set natsBootstrap.securitySignals.retentionDays=1 --set-string natsBootstrap.securitySignalsVolume.maxAge=24h > "$TMP/r.yaml"
[ "$(job_value "$TMP/r.yaml" NATS_SIGNALS_VOLUME_MAX_AGE)" = "24h" ] || fail "a volume max_age equal to the content window was not rendered"
ok "a volume max_age equal to the content stream's clamped window renders"
if render --set natsBootstrap.securitySignals.retentionDays=1 --set-string natsBootstrap.securitySignalsVolume.maxAge=25h > /dev/null 2> "$TMP/err"; then
  fail "a volume max_age above the content stream's max_age rendered; it must be refused"
fi
grep -qF "must not exceed the content security-signal stream's max_age (24h" "$TMP/err" \
  || fail "the volume max_age above the content window was refused for another reason: $(tail -1 "$TMP/err")"
ok "a volume max_age above the content stream's clamped max_age is refused, naming both"
for bad in 0h 1d 2.5h week; do
  if render --set-string "natsBootstrap.securitySignalsVolume.maxAge=$bad" > /dev/null 2> "$TMP/err"; then
    fail "volume maxAge=${bad} rendered; it must be refused"
  fi
  grep -qF "natsBootstrap.securitySignalsVolume.maxAge must be" "$TMP/err" \
    || fail "volume maxAge=${bad} was refused for another reason: $(tail -1 "$TMP/err")"
  ok "volume maxAge=${bad} is refused, naming the value"
done
vblock="$(awk '/ensure_stream GATEWAY_SECURITY_SIGNALS_VOLUME file/,/--no-deny-purge/' "$BS")"
[ -n "$vblock" ] || fail "the bootstrap does not create GATEWAY_SECURITY_SIGNALS_VOLUME"
for flag in '--subjects "gateway.security.volume.v1.*"' '--discard new' '--max-age "${SIGNALS_VOLUME_MAX_AGE}"' \
            '--max-bytes "${SIGNALS_VOLUME_MAX_BYTES}"' '--dupe-window "${SIGNALS_VOLUME_DUPE_WINDOW}"'; do
  grep -qF -- "$flag" <<<"$vblock" || fail "GATEWAY_SECURITY_SIGNALS_VOLUME is created without ${flag}"
done
grep -qF -- '--max-bytes "${SIGNALS_MAX_BYTES}"' <<<"$vblock" && fail "the volume stream shares the content stream's byte limit"
ok "the bootstrap creates GATEWAY_SECURITY_SIGNALS_VOLUME with discard new and its own max_age and byte limit"

render --set natsBootstrap.securitySignals.retentionDays=3 > "$TMP/a.yaml"
render --set natsBootstrap.securitySignals.retentionDays=3 > "$TMP/b.yaml"
cmp -s "$TMP/a.yaml" "$TMP/b.yaml" || fail "two renders of the same values differ"
ok "the chart renders twice to the same bytes"

echo "render-security-signal-stream: ${passed} assertion(s), 0 failed"
