#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202612040844-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  tests/e2e.sh
# @@Copyright        :  Copyright (c) 2025 APIManager
# @@Created          :  Friday, November 27, 2026 12:17 EST
# @@File             :  tests/e2e.sh
# @@Description      :  Run the server-rendered browser end-to-end suite in Docker.
# @@Changelog        :  Add non-delivering contact webhooks to the E2E fixture.
# @@TODO             :  None
# @@Other            :  Requires Docker.
# @@Resource         :  AI.md PART 28
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202612040844-git"
set -eo pipefail

if [ "$#" -ne 0 ]; then
  echo "Usage: $0" >&2
  exit 2
fi
if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker is required for browser E2E" >&2
  exit 69
fi

project_dir=$(git rev-parse --show-toplevel)
project_name=${project_dir##*/}
project_parent_dir=${project_dir%/*}
project_org=${project_parent_dir##*/}
internal_name=${INTERNAL_NAME:-$project_name}
echo "Browser E2E harness version ${VERSION}"
spec_version=$(sed -n 's/^const Current = "\([0-9][0-9]*\)"$/\1/p' "$project_dir/src/common/specversion/version.go")
if [[ ! "$spec_version" =~ ^[0-9]{12}$ ]]; then
  echo "ERROR: current application specification version is unavailable" >&2
  exit 1
fi
umask 077
project_tmp_dir=${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/$project_org/$internal_name}
mkdir -p "$project_tmp_dir/runs"
runtime_dir=$(mktemp -d "$project_tmp_dir/runs/${internal_name}-XXXXXX")
bin_dir=${BINDIR:-$runtime_dir/bin}
case "$bin_dir" in
  /*) ;;
  *) bin_dir="$project_tmp_dir/$bin_dir" ;;
esac
bin_dir=$(realpath -m -- "$bin_dir")
case "$bin_dir" in
  "$project_tmp_dir"/*) build_bin_dir=${bin_dir#"$project_tmp_dir"/} ;;
  *)
    echo "ERROR: BINDIR must be inside PROJECT_TMP_DIR" >&2
    exit 2
    ;;
esac
container_suffix=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
container_name="${project_name}-${container_suffix}"
network_name="${project_name}-e2e-${container_suffix}"
network_created=0
__cleanup() {
  local container_id
  if [ -s "$runtime_dir/container.cid" ]; then
    container_id=$(<"$runtime_dir/container.cid")
    docker stop "$container_id" >/dev/null 2>&1 || true
    docker rm "$container_id" >/dev/null 2>&1 || true
  fi
  if [ "$network_created" -eq 1 ]; then docker network rm "$network_name" >/dev/null 2>&1 || true; fi
  if [ -d "$runtime_dir" ] && [ ! -L "$runtime_dir" ]; then
    rm -r -- "$runtime_dir"
  fi
}
trap __cleanup EXIT INT TERM
mkdir -p "$bin_dir"
if docker network inspect "$network_name" >/dev/null 2>&1; then
  echo "ERROR: test network already exists: $network_name" >&2
  exit 1
fi
docker network create --driver bridge --subnet "${E2E_DOCKER_SUBNET:-198.18.0.0/24}" "$network_name" >/dev/null
network_created=1

echo "Building the host server and client with the project Go toolchain..."
go_cache=${GO_CACHE:-$project_tmp_dir/go/mod}
go_build=${GO_BUILD:-$project_tmp_dir/go/build}
mkdir -p "$go_cache" "$go_build"
build_container_suffix=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
build_container_name="${project_name}-${build_container_suffix}"
# The build script is intentionally passed literally to the container shell.
# shellcheck disable=SC2016
timeout -k 30 "${E2E_BUILD_TIMEOUT:-3600}" docker run --rm --no-healthcheck --name "$build_container_name" \
  --memory="${E2E_BUILD_MEM:-4g}" --cpus="${E2E_BUILD_CPUS:-2}" --cpu-shares="${E2E_BUILD_CPU_SHARES:-256}" \
  -v "$project_dir:/app:ro" -v "$project_tmp_dir:/project-tmp" -v "$go_cache:/usr/local/share/go/pkg/mod" -v "$go_build:/usr/local/share/go/cache" \
  -w /app -e PROJECT_TMP_DIR=/project-tmp -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e PROJECT_NAME="$project_name" -e BUILD_BIN_DIR="/project-tmp/$build_bin_dir" \
  casjaysdev/go:latest sh -c '
    set -eu
    mkdir -p "$BUILD_BIN_DIR"
    go build -buildvcs=false -gcflags "all=-N -l" -o "$BUILD_BIN_DIR/$PROJECT_NAME" ./src
    if [ -d src/client ]; then
      go build -buildvcs=false -gcflags "all=-N -l" -o "$BUILD_BIN_DIR/$PROJECT_NAME-cli" ./src/client
    fi
  '

echo "Running SSR, no-JavaScript, and full-browser scenarios in Docker..."
# The quoted block is the container-side script, whose variables expand in Docker.
# shellcheck disable=SC2016,SC2026
timeout -k 30 "${E2E_TIMEOUT:-2400}" docker run --rm --no-healthcheck --name "$container_name" \
  --cidfile "$runtime_dir/container.cid" --memory=8g --cpus=4 --cpu-shares=256 --network "$network_name" \
  -v "$project_dir:/app:ro" -v "$bin_dir:/binaries:ro" -v "$runtime_dir:/test" \
  -v "$go_cache:/usr/local/share/go/pkg/mod" -v "$go_build:/usr/local/share/go/cache" \
  -w /app -e HOME=/test/home -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e GOCACHE=/usr/local/share/go/cache -e GOMODCACHE=/usr/local/share/go/pkg/mod -e E2E_SPEC_VERSION="$spec_version" \
  -e TMPDIR=/test/tmp \
  -e DATABASE_DIR=/test/data/db/sqlite -e E2E_TEST_PATTERN \
  -e E2E_BASE_URL=http://127.0.0.1:64731 -e E2E_CONFIG_DIR=/test/config -e E2E_CHROME_PROFILE=/test/chrome-profile -e CHROME_BIN=/usr/bin/chromium-browser \
  casjaysdev/go:latest sh -c '
    set -eu
    apk upgrade --no-cache python3
    apk add --no-cache bash ca-certificates chromium curl jq tzdata
    mkdir -p /test/config /test/data /test/logs /test/home /test/tmp
    chmod 0711 /test
    chmod 700 /test/home
    cat >/test/config/server.yml <<CONFIG
server:
  spec_version: "$E2E_SPEC_VERSION"
  privacy:
    cookies:
      preferences:
        enabled: true
      analytics:
        enabled: true
  contact:
    abuse:
      webhooks:
        e2e: https://webhook.invalid/zipcodes-e2e-abuse
    general:
      webhooks:
        e2e: https://webhook.invalid/zipcodes-e2e-general
limit:
  rate:
    read:
      requests: 1000000
    write:
      requests: 1000000
    health:
      requests: 1000000
    auth_failures:
      requests: 1000000
    global_burst: 5000000
healthz:
  root_alias: true
scheduler:
  geoip_update:
    enabled: false
  blocklist_update:
    enabled: false
  cve_update:
    enabled: false
  update_check:
    enabled: false
  public_ip_refresh:
    enabled: false
CONFIG
    cat >/test/outbound-proxy.go <<'GO'
package main

import (
	"io"
	"net/http"
)

func main() {
	server := &http.Server{
		Addr: "127.0.0.1:64732",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "external requests are disabled in E2E tests")
		}),
	}
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		panic(err)
	}
}
GO
    go build -o /test/outbound-proxy /test/outbound-proxy.go
    /test/outbound-proxy >/test/outbound-proxy.log 2>&1 &
    proxy_pid=$!
    proxy_ready=0
    attempt=0
    while [ "$attempt" -lt 30 ]; do
      if curl -q -sS --max-time 1 --proxy http://127.0.0.1:64732 http://e2e-outbound.invalid/ -o /dev/null 2>/dev/null; then proxy_ready=1; break; fi
      attempt=$((attempt + 1))
      sleep 1
    done
    [ "$proxy_ready" -eq 1 ] || { cat /test/outbound-proxy.log >&2; exit 1; }
    export HTTP_PROXY=http://127.0.0.1:64732 HTTPS_PROXY=http://127.0.0.1:64732 http_proxy=http://127.0.0.1:64732 https_proxy=http://127.0.0.1:64732
    export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
    /binaries/zipcodes --version
    /binaries/zipcodes --debug --address 127.0.0.1 --port 64731 --config /test/config --data /test/data --logs /test/logs >/test/server.log 2>&1 &
    server_pid=$!
    __cleanup_server() {
      kill -TERM "$server_pid" 2>/dev/null || true
      cleanup_attempt=0
      while kill -0 "$server_pid" 2>/dev/null && [ "$cleanup_attempt" -lt 10 ]; do
        sleep 1
        cleanup_attempt=$((cleanup_attempt + 1))
      done
      if kill -0 "$server_pid" 2>/dev/null; then
        kill -KILL "$server_pid" 2>/dev/null || true
      fi
      wait "$server_pid" 2>/dev/null || true
      kill -TERM "$proxy_pid" 2>/dev/null || true
      wait "$proxy_pid" 2>/dev/null || true
    }
    trap __cleanup_server EXIT INT TERM
    ready=0
    attempt=0
    while [ "$attempt" -lt 300 ]; do
      if curl -q -LSsf --max-time 2 -H "Accept: text/html" http://127.0.0.1:64731/ >/test/home.html; then ready=1; break; fi
      attempt=$((attempt + 1))
      sleep 1
    done
    [ "$ready" -eq 1 ] || { cat /test/server.log >&2; exit 1; }
    if ! E2E_SERVER_PID="$server_pid" go test -timeout=28m -tags e2e -count=1 -v -run "${E2E_TEST_PATTERN:-.}" ./tests/e2e/... >/test/e2e.log 2>&1; then
      cat /test/e2e.log >&2
      cp /test/server.log /test/e2e-server.log
      echo "E2E artifacts: /test/e2e.log and /test/e2e-server.log" >&2
      exit 1
    fi
    cat /test/e2e.log
  '

echo "Browser E2E suite passed."

# - - - - - - - - - - - - - - - - - - - - - - - - - -
# ex: ts=2 sw=2 et filetype=sh
