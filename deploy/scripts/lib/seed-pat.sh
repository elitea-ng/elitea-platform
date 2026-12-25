# shellcheck shell=bash
# Seeded personal access tokens in the v2 format (issues 3523, 2960).
#
# A v2 bearer is `elitea_pat_<auth_core__token.lookup_no>_<secret>`; the row stores
# only secret_hash = SHA-256 of the 32 secret bytes. A dev or test stack that
# seeds a token row has to know the secret to call the API with it. These
# helpers DERIVE the secret from the deployment's PAT signing key and the row's
# uuid, so every script of the stack can rebuild the bearer of a seeded row
# from the same two inputs it used before, with no secret stored anywhere
# besides the key material the stack already keeps:
#
#   secret = HMAC-SHA256(signing key, "elitea/seed-pat/v1:" + uuid)   (32 bytes)
#
# This is for seeded rows of a throwaway stack only. A token a person creates
# gets its secret from crypto/rand in elitea-main and shows it once.
#
# Requires openssl. Source this file; it defines functions only.

# seed_pat_secret_raw <key-file> <uuid>: the 32 secret bytes on stdout.
seed_pat_secret_raw() {
  # The key's raw bytes, trailing newline included, as the Go harness reads them.
  local hexkey
  hexkey="$(od -An -v -tx1 "$1" | tr -d ' \n')"
  printf '%s' "elitea/seed-pat/v1:$2" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:${hexkey}" -binary
}

# seed_pat_secret_b64 <key-file> <uuid>: the secret as unpadded base64url
# (43 characters).
seed_pat_secret_b64() {
  seed_pat_secret_raw "$1" "$2" | openssl base64 -A | tr '+/' '-_' | tr -d '='
}

# seed_pat_hash_hex <key-file> <uuid>: SHA-256 of the secret bytes, as hex, for
# `decode('<hex>', 'hex')` in the secret_hash column.
seed_pat_hash_hex() {
  seed_pat_secret_raw "$1" "$2" | openssl dgst -sha256 -hex | sed 's/^.* //'
}

# seed_pat_bearer <reader-fn> <key-file> <uuid>: the bearer of the seeded row
# with this uuid. <reader-fn> takes one SQL string and echoes the result (the
# same shape resolve_seeded_driver takes). Prints nothing when the row is not
# there or is not a v2 row.
seed_pat_bearer() {
  local reader="$1" keyfile="$2" uuid="$3" id
  id="$("$reader" "SELECT lookup_no FROM public.auth_core__token
                    WHERE uuid = '${uuid}' AND secret_hash IS NOT NULL" </dev/null | tr -d '[:space:]')"
  if [ -z "$id" ]; then
    echo "seed-pat: no seeded v2 token row for uuid '${uuid}' (run the stack's seed-runtime step)" >&2
    return 0
  fi
  seed_pat_bearer_for "$id" "$keyfile" "$uuid"
}

# seed_pat_bearer_for <lookup-no> <key-file> <uuid>: the bearer, for a caller that
# already read the lookup number with the uuid.
seed_pat_bearer_for() {
  printf 'elitea_pat_%s_%s' "$1" "$(seed_pat_secret_b64 "$2" "$3")"
}
