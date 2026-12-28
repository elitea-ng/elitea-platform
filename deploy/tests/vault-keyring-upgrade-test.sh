#!/usr/bin/env bash
# The override that gives elitea-upgrade the vault key ring is the same as the one
# of elitea-main: the key ring file variable, the empty master key and the mount.
set -euo pipefail
cd "$(dirname "$0")/.."
python3 -I - <<'PY'
import sys
try:
    import yaml
except ImportError:
    sys.exit("pyyaml is required")
main = yaml.safe_load(open("docker-compose.vault-keyring.yml"))["services"]["elitea-main"]
upgrade = yaml.safe_load(open("docker-compose.vault-keyring-upgrade.yml"))["services"]["elitea-upgrade"]
for key in ("environment", "volumes"):
    if main[key] != upgrade[key]:
        sys.exit(f"elitea-upgrade differs from elitea-main in {key}: {upgrade[key]} / {main[key]}")
if "ELITEA_VAULT_KEYRING_FILE" not in upgrade["environment"]:
    sys.exit("the job has no key ring file variable")
print("ok: elitea-upgrade reads the key ring as elitea-main does")
PY
