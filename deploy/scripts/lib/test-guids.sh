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

# test_personal_project <user guid>: the GUID of the personal project that a seed
# makes for that user, the GUID of the user with the first eight digits 90100000.
test_personal_project() {
  case "${1:-}" in
    ????????-????-????-????-????????????) ;;
    *) echo "test_personal_project: '${1:-}' is not a GUID" >&2; return 1 ;;
  esac
  printf '90100000%s\n' "${1#????????}"
}

# The name that the project an installation creates itself shows. Nothing finds the
# project by it: the name is for what a person reads (the project switcher).
TEST_DEFAULT_PROJECT_NAME="Default Project"

# The project an installation creates itself is its project number 1. The upgrade
# (a fresh install converts in place) keeps the number and the GUID it gave in
# elitea_audit.guid_number_map, and that is where every seed reads the GUID. It is
# random, or the GUID of the public project setting when one is set. A name is not
# a key: a seed may create a project of the same name or rename this one.
TEST_DEFAULT_PROJECT_ID_SQL="SELECT guid FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 1"

# test_default_project_query: the SQL that gives the GUID of the project an
# installation creates itself. Run it with psql -tA; it prints one GUID, or
# nothing when the installation has not been converted (the upgrade did not run).
test_default_project_query() {
  printf '%s LIMIT 1' "$TEST_DEFAULT_PROJECT_ID_SQL"
}

# test_schema <guid>: the tenant schema of a project, p_ and its 32 hexadecimal digits.
test_schema() {
  case "${1:-}" in
    ????????-????-????-????-????????????) ;;
    *) echo "test_schema: '${1:-}' is not a GUID" >&2; return 1 ;;
  esac
  printf 'p_%s\n' "$(printf '%s' "$1" | tr -d '-' | tr 'A-F' 'a-f')"
}

# The account an installation creates itself is its user number 1, found in the same map.
TEST_FIRST_USER_ID_SQL="SELECT guid FROM elitea_audit.guid_number_map WHERE kind = 'user' AND old_number = 1"
