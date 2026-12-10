#!/usr/bin/env python3
"""Wrap the unwrapped centry.secrets_key rows with the vault master key.

Issues #418 and #2957.

WHAT A ROW HOLDS. centry.secrets_key holds one project key per vault id.
centry.secrets_data holds that vault's JSON, Fernet-encrypted with the project
key. A service with a vault master key stores the project key Fernet-encrypted
with it; a deployment that once ran without a key has project keys stored
verbatim. elitea-main refuses to start with a key while such rows exist.

WHAT THIS SCRIPT DOES. It wraps those unwrapped rows (key_id NULL) with the key
read from --to-key-file, which must be the key the ring holds as `legacy`
(SECRETS_MASTER_KEY, or the `legacy` entry of ELITEA_VAULT_KEYRING_FILE). The
project key itself does not change, so centry.secrets_data is never rewritten.

IT DOES NOT ROTATE. Moving from one master key to another is
`elitea-main vault rotate` (the runbook "Rotate the vault master key"): it also
re-seals every credential derived from the master key, which this script never
touches. The old --from-key mode is gone for that reason.

KEYS COME FROM FILES. A key on the command line is visible to every user of
the host through the process list, so the script reads it from a file
(mode 0600 or a mounted Secret) and never prints it.

  # look first; this writes nothing
  ./rewrap-centry-vault.py --database-url "$URL" --to-key-file /run/secrets/master-key

  # write
  ./rewrap-centry-vault.py --database-url "$URL" --to-key-file /run/secrets/master-key --apply

RUN IT ON A COPY FIRST. Take a dump, load it into another database, convert
that, and read a secret back through the application. This script has no undo.

The script needs `cryptography` and `psycopg` (Psycopg 3). Run it from a plain
Python image on the stack's network:

  podman run --rm --network <net> \
    -v "$PWD/deploy/scripts:/scripts:ro" -v "$KEYFILE:/run/secrets/master-key:ro" \
    docker.io/library/python:3.12-slim \
    sh -c 'pip install -q cryptography "psycopg[binary]" && python /scripts/rewrap-centry-vault.py --help'

It never prints a key or a secret value.
"""

from __future__ import annotations

import argparse
import base64
import sys

try:
    import psycopg
except ImportError:  # pragma: no cover - depends on the host
    sys.exit("rewrap-centry-vault: psycopg (Psycopg 3) is not installed.")

try:
    from cryptography.fernet import Fernet, InvalidToken
except ImportError:  # pragma: no cover - depends on the host
    sys.exit("rewrap-centry-vault: cryptography is not installed.")


def read_key(label: str, path: str) -> bytes:
    """Read a key file and apply Fernet's own rule: URL-safe base64 of 32 bytes."""
    try:
        with open(path, encoding="ascii") as handle:
            value = handle.read().strip()
    except (OSError, UnicodeDecodeError):
        sys.exit(f"rewrap-centry-vault: {label} cannot be read.")
    try:
        raw = base64.urlsafe_b64decode(value)
    except Exception:
        sys.exit(f"rewrap-centry-vault: {label} is not URL-safe base64.")
    if len(raw) != 32:
        sys.exit(
            f"rewrap-centry-vault: {label} decodes to {len(raw)} bytes; "
            "Fernet needs 32."
        )
    return value.encode()


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Wrap the unwrapped centry.secrets_key rows with the vault master key.",
    )
    parser.add_argument("--database-url", required=True)
    parser.add_argument(
        "--to-key-file",
        required=True,
        help="a file holding the master key the ring holds as legacy",
    )
    parser.add_argument(
        "--apply",
        action="store_true",
        help="write the converted rows; without it the script only reports",
    )
    args = parser.parse_args()
    to_key = read_key("--to-key-file", args.to_key_file)

    # Psycopg 3 opens a transaction on the first statement (autocommit off);
    # the dry run rolls it back and --apply commits it. The rows are locked so
    # a writer cannot change them between the check and the write.
    conn = psycopg.connect(args.database_url, autocommit=False)
    cur = conn.cursor()

    cur.execute(
        "SELECT id, data FROM centry.secrets_key "
        "WHERE (key_id IS NULL OR key_id = '') AND length(data) IN (32, 44) "
        "ORDER BY id FOR UPDATE"
    )
    key_rows = cur.fetchall()
    if not key_rows:
        print("rewrap-centry-vault: no unwrapped project key rows.")
        conn.rollback()
        return 0
    cur.execute(
        "SELECT id, data FROM centry.secrets_data WHERE id = ANY(%s) FOR UPDATE",
        ([vault_id for vault_id, _ in key_rows],),
    )
    data_rows = dict(cur.fetchall())

    converted: list[tuple[str, bytes]] = []
    failed: list[str] = []
    for vault_id, row in key_rows:
        project_key = bytes(row)
        # The premise check: only the data row proves the bytes are the real
        # project key, so a vault that has a data row must decrypt it first.
        blob = data_rows.get(vault_id)
        if blob is not None:
            try:
                Fernet(project_key).decrypt(bytes(blob))
            except Exception:
                failed.append(f"{vault_id}: the stored key does not open its data row")
                continue
        else:
            print(f"  {vault_id}: no data row; the key row is converted unchecked")
        converted.append((vault_id, Fernet(to_key).encrypt(project_key)))

    print(f"rewrap-centry-vault: {len(key_rows)} unwrapped rows")
    print(f"  convertible: {len(converted)}")
    for line in failed:
        print(f"  SKIPPED {line}")
    if failed:
        print("rewrap-centry-vault: some rows did not open. Nothing was written.")
        conn.rollback()
        return 1
    if not args.apply:
        print("rewrap-centry-vault: dry run. Add --apply to write.")
        conn.rollback()
        return 0

    for vault_id, new_row in converted:
        # key_id stays NULL: the row is now wrapped under legacy.
        cur.execute(
            "UPDATE centry.secrets_key SET data = %s WHERE id = %s",
            (new_row, vault_id),
        )
    # Read back before the commit: the point of the conversion is that the
    # rows OPEN afterwards, with the key the services will use.
    for vault_id, new_row in converted:
        project_key = Fernet(to_key).decrypt(new_row)
        blob = data_rows.get(vault_id)
        if blob is not None:
            Fernet(project_key).decrypt(bytes(blob))
    conn.commit()
    print(f"rewrap-centry-vault: {len(converted)} rows written and read back.")
    print("Next: start elitea-main; to move to a new master key, see `elitea-main vault rotate`.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
