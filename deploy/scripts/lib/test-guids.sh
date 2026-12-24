# shellcheck shell=bash
# The ids that a seed gives to objects it creates itself (ADR-0068). The same
# formula is in apps/elitea-web/scripts/lib/test-guids.mjs (TypeScript) and
# apps/elitea-web/scripts/lib/e2e-seed-prelude.sql (SQL); read the first for why.
#
#   test_guid 99      ->  00000000-0000-4000-8000-000000000099
#
# Sourced, not run. The Go tests use objectids.*FromTestNumber, whose version and
# variant digits are 0: the last 12 digits are the same number.

# test_guid <number>: the GUID of the seeded object with that number.
test_guid() {
  case "${1:-}" in
    '' | *[!0-9]*) echo "test_guid: '${1:-}' is not a whole number" >&2; return 1 ;;
  esac
  if [ "${#1}" -gt 12 ]; then
    echo "test_guid: '$1' has more than 12 digits" >&2
    return 1
  fi
  printf '00000000-0000-4000-8000-%012d\n' "$((10#$1))"
}

# The name of the project that an installation creates itself. Its GUID is random.
TEST_DEFAULT_PROJECT_NAME="Default Project"

# test_default_project_query: the SQL that finds the project an installation
# creates itself, by its name (a fresh install gives it a random GUID). Run it
# with psql -tA; it prints one GUID, or nothing when there is no such project.
test_default_project_query() {
  printf "SELECT id FROM centry.project WHERE name = '%s' ORDER BY create_success DESC, id LIMIT 1" "$TEST_DEFAULT_PROJECT_NAME"
}

# test_schema <guid>: the tenant schema of a project, p_ and its 32 hexadecimal digits.
test_schema() {
  case "${1:-}" in
    ????????-????-????-????-????????????) ;;
    *) echo "test_schema: '${1:-}' is not a GUID" >&2; return 1 ;;
  esac
  printf 'p_%s\n' "$(printf '%s' "$1" | tr -d '-' | tr 'A-F' 'a-f')"
}
