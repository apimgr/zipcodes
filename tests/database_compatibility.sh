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

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: Docker is required for database compatibility tests" >&2
  exit 69
fi

umask 077
mkdir -p "$project_tmp_dir/runs" "$project_tmp_dir/go/mod" "$project_tmp_dir/go/build"
run_dir=$(mktemp -d "$project_tmp_dir/runs/zipcodes-db-compat-XXXXXX")
random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d '[:space:]'
}

network_name="zipcodes-$(random_suffix)"
service_containers=()
cleanup() {
  for name in "${service_containers[@]}" "${test_container_name:-}"; do
    if [ -n "$name" ]; then
      docker rm --force -- "$name" >/dev/null 2>&1 || true
    fi
  done
  if [ -n "$network_name" ]; then
    docker network rm "$network_name" >/dev/null 2>&1 || true
  fi
  if [ -d "$run_dir" ]; then
    rm -r -- "$run_dir"
  fi
}
trap cleanup EXIT INT TERM

libsql_image=${ZIPCODES_TEST_LIBSQL_IMAGE:-ghcr.io/tursodatabase/libsql-server@sha256:df2fc3d8753aa096b0df0d1f2a16d6009442992f62b2bc6292d96b8a3f5f6de9}
postgres_image=${ZIPCODES_TEST_POSTGRES_IMAGE:-postgres:18-alpine@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5}
mysql_image=${ZIPCODES_TEST_MYSQL_IMAGE:-mysql:8.4@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea}
mariadb_image=${ZIPCODES_TEST_MARIADB_IMAGE:-mariadb:11.8@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8}
mssql_image=${ZIPCODES_TEST_MSSQL_IMAGE:-mcr.microsoft.com/mssql/server:2022-latest@sha256:aa8b3d8c1fcfbc2613c30c9f47df4cdb83cca7d1af3793809be23d9268dc8aff}

for image in "$libsql_image" "$postgres_image" "$mysql_image" "$mariadb_image" "$mssql_image"; do
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    docker pull "$image" >/dev/null
  fi
done

random_hex() {
  od -An -N24 -tx1 /dev/urandom | tr -d '[:space:]'
}

mysql_password=$(random_hex)
mariadb_password=$(random_hex)
mssql_password="Aa1!$(random_hex)"
libsql_test_token=$(random_hex)

cat >"$run_dir/postgres.env" <<EOF
POSTGRES_DB=zipcodes_compat
POSTGRES_USER=zipcodes_compat
POSTGRES_HOST_AUTH_METHOD=trust
EOF
cat >"$run_dir/mysql.env" <<EOF
MYSQL_DATABASE=zipcodes_compat
MYSQL_USER=zipcodes_compat
MYSQL_PASSWORD=$mysql_password
MYSQL_ALLOW_EMPTY_PASSWORD=1
EOF
cat >"$run_dir/mariadb.env" <<EOF
MARIADB_DATABASE=zipcodes_compat
MARIADB_USER=zipcodes_compat
MARIADB_PASSWORD=$mariadb_password
MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1
EOF
cat >"$run_dir/mssql.env" <<EOF
ACCEPT_EULA=Y
MSSQL_PID=Developer
MSSQL_SA_PASSWORD=$mssql_password
EOF
: >"$run_dir/empty.env"
docker network create "$network_name" >/dev/null
start_service() {
  local alias=$1 image=$2 env_file=$3 memory=$4
  local name
  name="zipcodes-$(random_suffix)"
  service_containers+=("$name")
  docker run --detach --name "$name" --network "$network_name" --network-alias "$alias" \
    --memory="$memory" --cpus="${DOCKER_CPUS:-2}" --env-file "$env_file" "$image" >/dev/null
}

start_service zipcodes-db-libsql "$libsql_image" "$run_dir/empty.env" 768m
start_service zipcodes-db-postgres "$postgres_image" "$run_dir/postgres.env" 768m
start_service zipcodes-db-mysql "$mysql_image" "$run_dir/mysql.env" 1024m
start_service zipcodes-db-mariadb "$mariadb_image" "$run_dir/mariadb.env" 768m
start_service zipcodes-db-mssql "$mssql_image" "$run_dir/mssql.env" 3072m

for attempt in $(seq 1 120); do
  running=true
  for name in "${service_containers[@]}"; do
    if [ "$(docker inspect --format '{{.State.Running}}' "$name" 2>/dev/null || true)" != true ]; then
      running=false
      break
    fi
  done
  if [ "$running" = true ]; then
    break
  fi
  if [ "$attempt" -eq 120 ]; then
    echo "ERROR: a disposable database service did not start" >&2
    exit 1
  fi
  sleep 1
done

test_container_name="zipcodes-$(random_suffix)"
service_ips=()
for index in "${!service_containers[@]}"; do
  service_ip=$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "${service_containers[$index]}")
  if [ -z "$service_ip" ]; then
    echo "ERROR: disposable database service has no network address" >&2
    exit 1
  fi
  service_ips+=("$service_ip")
done
cat >"$run_dir/test.env" <<EOF
ZIPCODES_TEST_LIBSQL_URL=http://${service_ips[0]}:8080
ZIPCODES_TEST_LIBSQL_TOKEN=$libsql_test_token
ZIPCODES_TEST_POSTGRES_URL=postgres://zipcodes_compat@${service_ips[1]}:5432/zipcodes_compat?sslmode=disable
ZIPCODES_TEST_MYSQL_URL=mysql://zipcodes_compat:$mysql_password@${service_ips[2]}:3306/zipcodes_compat
ZIPCODES_TEST_MARIADB_URL=mariadb://zipcodes_compat:$mariadb_password@${service_ips[3]}:3306/zipcodes_compat
ZIPCODES_TEST_MSSQL_URL=sqlserver://sa:$mssql_password@${service_ips[4]}:1433?database=master&encrypt=disable
EOF

docker run --rm --name "$test_container_name" --network "$network_name" \
  --memory="${DOCKER_MEM:-4g}" --cpus="${DOCKER_CPUS:-2}" \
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
  --env-file "$run_dir/test.env" \
  casjaysdev/go:latest go test -v -timeout=20m -count=1 ./src/database -run '^TestDatabaseTimestampCompatibility$'
