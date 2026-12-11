#!/usr/bin/env bash
# ci-secure-test-env.sh — provision the secured NATS permission tests (#1076)
# on a CI runner, and export their environment to $GITHUB_ENV.
#
#   scripts/nats/ci-secure-test-env.sh
#
# 1. Renders the elitea chart's bundled NATS server's own nats.conf (render-secure-conf.sh), scale-1
#    and HA — the permission table and the route TLS under test are the
#    chart's, never a copy.
# 2. Downloads the nats CLI the bootstrap script runs (pinned version and
#    SHA-256), because the tests create the JetStream assets with the real
#    bootstrap.sh exactly as the hook Job does.
# 3. Copies nats-server out of the chart's pinned NATS image when ELITEA_TEST_NATS_SERVER_BIN
#    is not already set (ci-go.yml copies it out of its nats service container);
#    on eng-runner, which has no docker, takes the image's own. Either way it
#    checks the version is the chart's pin.
# 4. Sets ELITEA_REQUIRE_NATS_SECURE_TEST=1, so a missing piece FAILS the
#    tests instead of skipping them: a permission test that skipped would
#    read exactly like one that passed.
set -euo pipefail

: "${RUNNER_TEMP:?RUNNER_TEMP is not set; this script is for CI runners}"
: "${GITHUB_ENV:?GITHUB_ENV is not set; this script is for GitHub Actions}"
root="$(cd "$(dirname "$0")/../.." && pwd)"

# The chart's NATS release (deploy/helm/elitea values: nats image tag).
NATS_SERVER_VERSION="2.15.3"
NATSCLI_VERSION="0.5.1"
NATSCLI_SHA256="f8a3e106deebed7afe736b7090359bda3aa62a04b310440bedc1d11a93c0ab4f"

python3 -c 'import yaml' 2>/dev/null \
  || python3 -m pip install --quiet --disable-pip-version-check pyyaml

conf="${RUNNER_TEMP}/nats-secure.conf"
bash "${root}/scripts/nats/render-secure-conf.sh" "$conf"
# The HA profile, for the route identity test (natstest.StartCluster).
ha_conf="${RUNNER_TEMP}/nats-secure-ha.conf"
bash "${root}/scripts/nats/render-secure-conf.sh" "$ha_conf" "${root}/deploy/helm/elitea/values-nats-ha.yaml"

zip="${RUNNER_TEMP}/natscli.zip"
# Through the API (gh, the job's GH_TOKEN), not the github.com release
# download link, which answers 504 for long stretches.
# Bounded retry: the release API answers 5xx now and then.
for attempt in 1 2 3 4; do
  gh release download "v${NATSCLI_VERSION}" --repo nats-io/natscli \
    --pattern "nats-${NATSCLI_VERSION}-linux-amd64.zip" --output "$zip" --clobber && break
  [ "$attempt" -lt 4 ] || exit 1
  echo "::warning::release download failed (attempt $attempt of 4); retrying"
  sleep $((attempt * 15))
done
echo "${NATSCLI_SHA256}  ${zip}" | sha256sum -c -
unzip -o -q "$zip" -d "${RUNNER_TEMP}/natscli"
cli="${RUNNER_TEMP}/natscli/nats-${NATSCLI_VERSION}-linux-amd64/nats"
chmod +x "$cli"
"$cli" --version

server="${ELITEA_TEST_NATS_SERVER_BIN:-}"
if [ -z "$server" ] && [ "${RUNNER_ENVIRONMENT:-}" = self-hosted ]; then
  # eng-runner has no container engine; its image ships the same pin
  # (deploy/ci-runners/image), checked below.
  server="$(command -v nats-server)" || { echo "this runner has no nats-server and no docker" >&2; exit 1; }
elif [ -z "$server" ]; then
  # The scratch image has no shell, so read the binary's path from the
  # image's entrypoint instead of asking a shell inside the container.
  ctr="$(docker create "nats:${NATS_SERVER_VERSION}")"
  path_in_image="$(docker inspect --format '{{index .Config.Entrypoint 0}}' "nats:${NATS_SERVER_VERSION}")"
  [ -n "$path_in_image" ]
  server="${RUNNER_TEMP}/nats-server"
  docker cp "${ctr}:${path_in_image}" "$server"
  docker rm "$ctr" >/dev/null
  chmod +x "$server"
fi
# Whichever way it came, it is the chart's pin: a permission test against
# another release would not test what ships.
got="$("$server" --version)"
echo "$got"
case "$got" in
  *"v${NATS_SERVER_VERSION}"*) ;;
  *) echo "nats-server is '${got}', the chart pins ${NATS_SERVER_VERSION}" >&2; exit 1 ;;
esac

{
  echo "ELITEA_TEST_NATS_SECURE_CONF=${conf}"
  echo "ELITEA_TEST_NATS_SECURE_HA_CONF=${ha_conf}"
  echo "ELITEA_TEST_NATS_CLI_BIN=${cli}"
  echo "ELITEA_TEST_NATS_SERVER_BIN=${server}"
  echo "ELITEA_REQUIRE_NATS_SECURE_TEST=1"
} >> "$GITHUB_ENV"
echo "secured NATS permission tests provisioned"
