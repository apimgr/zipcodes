#!/usr/bin/env bash
# shellcheck shell=bash
#
# @@Version       : 202612281925-git
# @@License       : MIT
# @@File          : tests/database_compatibility.sh
# @@Description   : Run the manual SQL-driver timestamp compatibility suite.
# @@Resource      : AI.md PART 10

set -euo pipefail

if [ "$#" -ne 0 ]; then
  echo "Usage: $0" >&2
  exit 2
fi

project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
project_name=${PROJECT_NAME:-$(basename -- "$project_dir")}
project_org=${PROJECT_ORG:-$(sed -n 's/^project_org:[[:space:]]*//p' "$project_dir/IDEA.md" | head -n1 | tr -d '[:space:]')}
if [ -z "$project_org" ]; then
  project_org=$(basename -- "$(dirname -- "$project_dir")")
fi
project_internal_name=${INTERNAL_NAME:-$(sed -n 's/^internal_name:[[:space:]]*//p' "$project_dir/IDEA.md" | head -n1 | tr -d '[:space:]')}
if [ -z "$project_internal_name" ]; then
  project_internal_name=$project_name
fi
project_tmp_dir=${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/$project_org/$project_internal_name}
project_tmp_dir=$(realpath -m -- "$project_tmp_dir")
case "$project_tmp_dir" in
  "$project_dir" | "$project_dir"/*)
    echo "ERROR: PROJECT_TMP_DIR must be outside the checkout" >&2
    exit 2
    ;;
esac

required_variables=(
  ZIPCODES_TEST_LIBSQL_URL
  ZIPCODES_TEST_POSTGRES_URL
  ZIPCODES_TEST_MYSQL_URL
  ZIPCODES_TEST_MARIADB_URL
  ZIPCODES_TEST_MSSQL_URL
)
missing=()
for variable in "${required_variables[@]}"; do
  if [ -z "${!variable:-}" ]; then
    missing+=("$variable")
  fi
done
if [ "${#missing[@]}" -gt 0 ]; then
  printf 'ERROR: set database compatibility connection variables: %s\n' "${missing[*]}" >&2
  exit 2
fi
if [ "${DATABASE_COMPATIBILITY_EXECUTION:-docker}" = container ]; then
  exec go test -count=1 ./src/database -run '^TestDatabaseTimestampCompatibility$'
fi
if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: Docker is required for database compatibility tests" >&2
  exit 69
fi

umask 077
mkdir -p "$project_tmp_dir/runs" "$project_tmp_dir/go/mod" "$project_tmp_dir/go/build"
run_dir=$(mktemp -d "$project_tmp_dir/runs/zipcodes-db-compat-XXXXXX")
cleanup() {
  if [ -d "$run_dir" ]; then
    rm -r -- "$run_dir"
  fi
}
trap cleanup EXIT INT TERM

container_name="zipcodes-db-compat-${BASHPID}-$(date +%s)"
docker run --rm --name "$container_name" --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
  -v "$project_dir:/app:ro" \
  -v "$project_tmp_dir:/project-tmp" \
  -v "$project_tmp_dir/go/mod:/usr/local/share/go/pkg/mod" \
  -v "$project_tmp_dir/go/build:/usr/local/share/go/cache" \
  -w /app \
  -e PROJECT_TMP_DIR=/project-tmp \
  -e GOMODCACHE=/usr/local/share/go/pkg/mod \
  -e GOCACHE=/usr/local/share/go/cache \
  -e CGO_ENABLED=0 \
  -e GOFLAGS=-buildvcs=false \
  -e ZIPCODES_TEST_LIBSQL_URL \
  -e ZIPCODES_TEST_LIBSQL_TOKEN \
  -e ZIPCODES_TEST_POSTGRES_URL \
  -e ZIPCODES_TEST_MYSQL_URL \
  -e ZIPCODES_TEST_MARIADB_URL \
  -e ZIPCODES_TEST_MSSQL_URL \
  casjaysdev/go:latest go test -count=1 ./src/database -run '^TestDatabaseTimestampCompatibility$'
