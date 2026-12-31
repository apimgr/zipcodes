#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202611290219-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  tests/docker.sh
# @@Copyright        :  Copyright (c) 2026 APIManager
# @@Created          :  Sunday, November 29, 2026 00:38 EST
# @@File             :  tests/docker.sh
# @@Description      :  Build and validate server and client binaries in Docker.
# @@Changelog        :  Align test script metadata with project conventions.
# @@TODO             :  None
# @@Other            :  Requires Docker.
# @@Resource         :  AI.md PART 28
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202611290219-git"
set -eo pipefail

if [ "$#" -ne 0 ]; then
  echo "Usage: $0" >&2
  exit 2
fi
if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker not found: binary validation requires Docker" >&2
  exit 69
fi

project_dir=$(git rev-parse --show-toplevel)
project_name=$(basename "$project_dir")
echo "Running binary checks with harness version ${VERSION}..."
project_org=$(basename "$(dirname "$project_dir")")
internal_name=${INTERNAL_NAME:-$project_name}
umask 077
project_tmp_dir=${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/$project_org/$internal_name}
mkdir -p "$project_tmp_dir/runs"
runtime_dir=$(mktemp -d "$project_tmp_dir/runs/${internal_name}-XXXXXX")
binary_dir=${BINDIR:-$runtime_dir/bin}
case "$binary_dir" in
  /*) ;;
  *) binary_dir="$project_tmp_dir/$binary_dir" ;;
esac
binary_dir=$(realpath -m -- "$binary_dir")
case "$binary_dir" in
  "$project_tmp_dir"/*) build_bin_dir=${binary_dir#"$project_tmp_dir"/} ;;
  *)
    echo "ERROR: BINDIR must be inside PROJECT_TMP_DIR" >&2
    exit 2
    ;;
esac
container_suffix=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
container_name="${project_name}-${container_suffix}"
network_name="${project_name}-${container_suffix}"
network_subnet=${DOCKER_TEST_SUBNET:-198.18.1.0/24}
network_created=0
cleanup() {
  if [ -s "$runtime_dir/container.cid" ]; then
    container_id=$(cat "$runtime_dir/container.cid")
    docker stop "$container_id" >/dev/null 2>&1 || true
    docker rm "$container_id" >/dev/null 2>&1 || true
  fi
  if [ "$network_created" -eq 1 ]; then docker network rm "$network_name" >/dev/null 2>&1 || true; fi
  rm -rf "$runtime_dir"
}
trap cleanup EXIT INT TERM
if docker network inspect "$network_name" >/dev/null 2>&1; then
  echo "ERROR: test network already exists: $network_name" >&2
  exit 1
fi
docker network create --driver bridge --subnet "$network_subnet" "$network_name" >/dev/null
network_created=1

echo "Building server and CLI binaries with the project Go toolchain..."
go_cache=${GO_CACHE:-$project_tmp_dir/go/mod}
go_build=${GO_BUILD:-$project_tmp_dir/go/build}
build_timeout=${DOCKER_TIMEOUT:-3600}
build_memory=${DOCKER_MEM:-4g}
build_cpus=${DOCKER_CPUS:-2}
build_cpu_shares=${DOCKER_CPU_SHARES:-256}
mkdir -p "$go_cache" "$go_build" "$binary_dir"
build_container_name="${project_name}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
# The build script is intentionally passed literally to the container shell.
# shellcheck disable=SC2016
timeout -k 30 "$build_timeout" docker run --rm --no-healthcheck --name "$build_container_name" \
  --memory="$build_memory" --cpus="$build_cpus" --cpu-shares="$build_cpu_shares" \
  -v "$project_dir:/app:ro" \
  -v "$project_tmp_dir:/project-tmp" \
  -v "$go_cache:/usr/local/share/go/pkg/mod" \
  -v "$go_build:/usr/local/share/go/cache" \
  -w /app -e PROJECT_TMP_DIR=/project-tmp -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e PROJECT_NAME="$project_name" -e BUILD_BIN_DIR="/project-tmp/$build_bin_dir" \
  casjaysdev/go:latest sh -c '
    set -eu
    go generate ./src/swagger
    go build -buildvcs=false -gcflags "all=-N -l" -o "$BUILD_BIN_DIR/$PROJECT_NAME" ./src
    if [ -d src/client ]; then
      go build -buildvcs=false -gcflags "all=-N -l" -o "$BUILD_BIN_DIR/$PROJECT_NAME-cli" ./src/client
    fi
  '

echo "Checking binary behavior and HTTP routes in an isolated Alpine container..."
timeout -k 30 900 docker run --rm --no-healthcheck --name "$container_name" \
  --cidfile "$runtime_dir/container.cid" --memory=1g --cpus=1 --cpu-shares=256 --network "$network_name" \
  -v "$binary_dir:/app:ro" -v "$runtime_dir:/test" \
  -e HOME=/test/home alpine:latest sh -s <<'CONTAINER'
    set -eu
    apk add --no-cache curl bash file jq tor i2pd tzdata ca-certificates
    mkdir -p /test/config /test/data /test/logs /test/home /test/headers
    chmod 0711 /test
    /app/zipcodes --version
    /app/zipcodes --help >/test/server-help.txt
    /app/zipcodes-cli --version
    /app/zipcodes-cli --help >/test/client-help.txt
    cp /app/zipcodes /test/renamed-server
    chmod +x /test/renamed-server
    /test/renamed-server --help >/test/renamed-server-help.txt 2>&1
    grep "renamed-server" /test/renamed-server-help.txt >/dev/null
    cp /app/zipcodes-cli /test/renamed-client
    chmod +x /test/renamed-client
    /test/renamed-client --help >/test/renamed-client-help.txt 2>&1
    grep "renamed-client" /test/renamed-client-help.txt >/dev/null
    /app/zipcodes --address 0.0.0.0 --port 18080 --config /test/config --data /test/data --logs /test/logs >/test/server.log 2>&1 &
    server_pid=$!
    trap "kill $server_pid 2>/dev/null || true; wait $server_pid 2>/dev/null || true" EXIT INT TERM
    ready=0
    attempt=0
    while [ "$attempt" -lt 30 ]; do
      if curl --fail --silent --header "Accept: application/json" http://127.0.0.1:18080/server/healthz >/test/health.json \
        && jq -e '.checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok"' /test/health.json >/dev/null; then ready=1; break; fi
      attempt=$((attempt + 1))
      sleep 1
    done
    [ "$ready" -eq 1 ] || { cat /test/server.log >&2; exit 1; }
    base=http://127.0.0.1:18080
    api=$base/api/v1
    : > /test/cli.yml
    chmod 600 /test/cli.yml
    client_zip=$(/app/zipcodes-cli --server "$base" --config /test/cli.yml --output json lookup 90210)
    printf '%s' "$client_zip" | jq -e '.city == "Beverly Hills"' >/dev/null
    client_health=$(/app/zipcodes-cli --server "$base" --config /test/cli.yml api GET /api/v1/server/healthz)
    printf '%s' "$client_health" | jq -e '
      .ok == true and (
        (.data.status == "healthy" and ([.data.checks[] | select(. != "ok")] | length == 0)) or
        (.data.status == "degraded" and
          .data.checks.database == "ok" and .data.checks.cache == "ok" and
          .data.checks.disk == "ok" and .data.checks.scheduler == "ok" and
          .data.checks.data_zipcodes == "ok" and
          ([.data.checks | to_entries[] | select(.value != "ok") | .key] - ["tor", "i2p"] | length == 0) and
          ([.data.checks | to_entries[] | select(.value != "ok") | .key] | any(. == "tor" or . == "i2p")) and
          ((.data.checks.tor != "degraded" or (.data.features.tor.status == "starting" or .data.features.tor.status == "unavailable")) and
           (.data.checks.i2p != "degraded" or (.data.features.i2p.status == "starting" or .data.features.i2p.status == "unavailable")))
        )
      )' >/dev/null
    owner_response=$(/app/zipcodes-cli --server "$base" --config /test/cli.yml api POST /api/v1/server/preferences/tokens/primary)
    owner_token=$(printf '%s' "$owner_response" | jq -er '.data.owner_token')
    linked_response=$(/app/zipcodes-cli --server "$base" --config /test/cli.yml --token "$owner_token" api POST /api/v1/server/preferences/tokens '{"name":"docker-cli","expires":"30d"}')
    linked_token=$(printf '%s' "$linked_response" | jq -er '.data.linked_token')
    linked_auth=$(/app/zipcodes-cli --server "$base" --config /test/cli.yml --token "$linked_token" api GET /api/v1/server/auth/check)
    printf '%s' "$linked_auth" | jq -e '.data.kind == "owner"' >/dev/null
    if /app/zipcodes-cli --server "$base" --config /test/cli.yml --token invalid-token api GET /api/v1/server/auth/check >/test/cli-invalid.json 2>/test/cli-invalid.err; then
      echo "CLI accepted an invalid token" >&2
      exit 1
    fi
    grep -q '401 Unauthorized' /test/cli-invalid.err
    echo "CLI command and token checks passed."
    health_status=$(curl --fail --silent --show-error --header "Accept: application/json" "$base/server/healthz")
    printf "%s" "$health_status" | jq -e '.checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok"' >/dev/null
    tor_skipped=0
    i2p_skipped=0
    printf "%s" "$health_status" | jq -e '.features.i2p.enabled == true and .features.i2p.provider == "i2pd"' >/dev/null
    printf "%s" "$health_status" | jq -e '.features.tor.enabled == true and (.features.tor.status == "disabled" or .features.tor.status == "starting" or .features.tor.status == "healthy" or .features.tor.status == "unavailable")' >/dev/null
    for seconds in $(seq 1 "${TOR_WAIT:-300}"); do
      health_status=$(curl --fail --silent --show-error --header "Accept: application/json" "$base/server/healthz")
      [ "$(printf "%s" "$health_status" | jq -r '.features.tor.status')" = healthy ] && break
      sleep 1
    done
    if [ "$(printf "%s" "$health_status" | jq -r '.features.tor.status')" = healthy ]; then
      printf "%s" "$health_status" | jq -e '.features.tor.hostname | test("^[a-z2-7]{56}\\.onion$")' >/dev/null
      printf "%s" "$health_status" | jq -e '.checks.tor == "ok"' >/dev/null
    elif [ "${REQUIRE_OVERLAY:-0}" = 1 ]; then
      echo "Tor did not become healthy within ${TOR_WAIT:-300}s" >&2
      exit 1
    else
      if [ "${REQUIRE_OVERLAY:-0}" = 1 ] || curl --fail --silent --max-time 5 https://check.torproject.org/ >/dev/null 2>&1; then
        echo "Tor did not become healthy within ${TOR_WAIT:-300}s" >&2
        exit 1
      fi
      printf "%s" "$health_status" | jq -e '(.features.tor.status == "starting" or .features.tor.status == "unavailable") and .checks.tor == "degraded"' >/dev/null
      tor_skipped=1
      echo "SKIP: Tor bootstrap requires outbound network; overlay health was not counted as full health" >&2
    fi
    for seconds in $(seq 1 "${I2P_WAIT:-600}"); do
      health_status=$(curl --fail --silent --show-error --header "Accept: application/json" "$base/server/healthz")
      [ "$(printf "%s" "$health_status" | jq -r '.features.i2p.status')" = healthy ] && break
      sleep 1
    done
    if [ "$(printf "%s" "$health_status" | jq -r '.features.i2p.status')" = healthy ]; then
      printf "%s" "$health_status" | jq -e '.features.i2p.hostname | test("^[a-z2-7]{52}\\.b32\\.i2p$")' >/dev/null
      printf "%s" "$health_status" | jq -e '.checks.i2p == "ok"' >/dev/null
    elif [ "${REQUIRE_OVERLAY:-0}" = 1 ]; then
      echo "I2P did not become healthy within ${I2P_WAIT:-600}s" >&2
      exit 1
    else
      if [ "${REQUIRE_OVERLAY:-0}" = 1 ] || curl --fail --silent --max-time 5 https://check.torproject.org/ >/dev/null 2>&1; then
        echo "I2P did not become healthy within ${I2P_WAIT:-600}s" >&2
        exit 1
      fi
      printf "%s" "$health_status" | jq -e '(.features.i2p.status == "starting" or .features.i2p.status == "unavailable") and .checks.i2p == "degraded"' >/dev/null
      i2p_skipped=1
      echo "SKIP: I2P bootstrap requires outbound network; overlay health was not counted as full health" >&2
    fi
    if [ "$tor_skipped" -eq 1 ] || [ "$i2p_skipped" -eq 1 ]; then
      printf "%s" "$health_status" | jq -e '.status == "degraded" and .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and .checks.cve_nvd == "ok" and .checks.geoip_city_ipv4 == "ok" and .checks.geoip_city_ipv6 == "ok" and .checks.geoip_country == "ok" and .checks.geoip_asn == "ok" and (([.checks | to_entries[] | select(.value != "ok") | .key] - ["tor", "i2p"]) | length == 0)' >/dev/null
      if [ "$tor_skipped" -eq 1 ]; then printf "%s" "$health_status" | jq -e '.checks.tor == "degraded"' >/dev/null; fi
      if [ "$i2p_skipped" -eq 1 ]; then printf "%s" "$health_status" | jq -e '.checks.i2p == "degraded"' >/dev/null; fi
    else
      printf "%s" "$health_status" | jq -e '.status == "healthy" and ([.checks | to_entries[] | select(.value != "ok")] | length == 0) and .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and .checks.cve_nvd == "ok" and .checks.geoip_city_ipv4 == "ok" and .checks.geoip_city_ipv6 == "ok" and .checks.geoip_country == "ok" and .checks.geoip_asn == "ok" and .checks.tor == "ok" and .checks.i2p == "ok"' >/dev/null
    fi
    curl --fail --silent --show-error --header "Accept: text/html" "$base/" >/test/home.html
    curl --fail --silent --show-error --header "Accept: text/html" "$base/search?q=90210" >/test/search.html
    curl --fail --silent --show-error --header "Accept: application/json" "$api/zipcodes/90210" >/test/zip.json
    curl --fail --silent --show-error --header "Accept: text/plain" "$api/zipcodes/90210.txt" >/test/zip.txt
    curl --fail --silent --show-error "$api/zipcodes/search?q=90210" >/test/search.json
    curl --fail --silent --show-error "$api/zipcodes/autocomplete?q=902" >/test/autocomplete.json
    curl --fail --silent --show-error "$api/zipcodes/nearby?zip=90210&radius=10" >/test/nearby.json
    curl --fail --silent --show-error "$api/zipcodes/city/Beverly%20Hills" >/test/city.json
    curl --fail --silent --show-error "$api/zipcodes/state/CA" >/test/state.json
    curl --fail --silent --show-error "$api/zipcodes/stats" >/test/stats.json
    curl --fail --silent --show-error "$api/zipcodes/random" >/test/random.json
    curl --fail --silent --show-error "$api/zipcodes.json" >/test/zipcodes.json
    curl --fail --silent --show-error "$api/zipcodes/stats.txt" >/test/stats.txt
    curl --fail --silent --show-error "$api/zipcodes/random.txt" >/test/random.txt
    curl --fail --silent --show-error "$api/me" >/test/me.json
    curl --fail --silent --show-error "$api/geoip?ip=127.0.0.1" >/test/geoip.json
    curl --fail --silent --show-error "$api/geoip.txt?ip=127.0.0.1" >/test/geoip.txt
    curl --fail --silent --show-error --header "Content-Type: application/json" --data '{"ips":["127.0.0.1"]}' "$api/geoip/batch" >/test/geoip-batch.json
    curl --fail --silent --show-error --header "Accept: application/json" "$base/server/healthz" >/test/health.json
    curl --fail --silent --show-error --header "Accept: text/plain" "$base/server/healthz" >/test/health.txt
    curl --fail --silent --show-error --header "Accept: text/html" "$base/server/healthz" >/test/health.html
    curl --fail --silent --show-error "$api/server/swagger" >/test/openapi.json
    curl --fail --silent --show-error "$base/server/docs/swagger" >/test/swagger.html
    curl --fail --silent --show-error "$base/server/docs/graphql" >/test/graphql.html
    curl --fail --silent --show-error "$base/server/about" >/test/about.html
    curl --fail --silent --show-error "$base/server/help" >/test/help.html
    curl --fail --silent --show-error "$base/server/privacy" >/test/privacy.html
    curl --fail --silent --show-error "$base/server/terms" >/test/terms.html
    curl --fail --silent --show-error "$base/server/preferences" >/test/preferences.html
    curl --fail --silent --show-error "$base/server/preferences/tokens" >/test/tokens.html
    curl --fail --silent --show-error "$base/server/preferences/sync" >/test/preferences-sync.html
    curl --fail --silent --show-error "$base/server/help/mcp" >/test/mcp-help.html
    curl --fail --silent --show-error "$base/server/security" >/test/security.html
    curl --fail --silent --show-error "$base/server/security/policy" >/test/security-policy.html
    curl --fail --silent --show-error "$base/server/security/thanks" >/test/security-thanks.html
    curl --fail --silent --show-error "$base/server/dpo" >/test/dpo.html
    for page in / /search /server/about /server/help /server/privacy /server/terms /server/preferences /server/preferences/sync /server/preferences/tokens /server/security /server/security/policy /server/security/thanks /server/dpo /server/docs/swagger /server/docs/graphql; do
      curl --fail --silent --show-error --header "Accept: text/html" "$base$page" >/dev/null
      curl --fail --silent --show-error --header "Accept: text/plain" "$base$page" >/dev/null
    done
    for route in "/zipcodes/90210" "/zipcodes/search?q=90210" "/zipcodes/autocomplete?q=902" "/zipcodes/nearby?zip=90210&radius=10" "/zipcodes/city/Beverly%20Hills" "/zipcodes/state/CA" "/zipcodes/stats" "/zipcodes/random" "/zipcodes.json" "/me" "/geoip?ip=127.0.0.1"; do
      curl --fail --silent --show-error --header "Accept: application/json" "$api$route" >/dev/null
      curl --fail --silent --show-error --header "Accept: text/plain" "$api$route" >/dev/null
    done
    curl --fail --silent --show-error "$base/server/healthz" --dump-header /test/headers/health-json.txt --header "Accept: application/json" >/dev/null
    curl --fail --silent --show-error "$base/server/healthz" --dump-header /test/headers/health-text.txt --header "Accept: text/plain" >/dev/null
    curl --fail --silent --show-error "$base/server/healthz" --dump-header /test/headers/health-html.txt --header "Accept: text/html" >/dev/null
    curl --fail --silent --show-error "$base/sitemap.xml" >/test/sitemap.xml
    curl --fail --silent --show-error "$base/feed.xml" >/test/feed.xml
    curl --fail --silent --show-error "$base/rss.xml" >/test/rss.xml
    curl --fail --silent --show-error "$base/robots.txt" >/test/robots.txt
    curl --fail --silent --show-error "$base/security.txt" >/test/security.txt
    curl --fail --silent --show-error "$base/favicon.ico" >/test/favicon.ico
    curl --fail --silent --show-error "$base/manifest.json" >/test/manifest.json
    curl --fail --silent --show-error "$base/sw.js" >/test/sw.js
    curl --fail --silent --show-error "$base/llms.txt" >/test/llms.txt
    curl --fail --silent --show-error "$base/.well-known/llms.txt" >/test/well-known-llms.txt
    grep "90210" /test/zip.json >/dev/null
    grep "90210" /test/zip.txt >/dev/null
    grep "Beverly Hills" /test/search.html >/dev/null
    grep "Beverly Hills" /test/search.json >/dev/null
    grep "90210" /test/autocomplete.json >/dev/null
    grep "90210" /test/nearby.json >/dev/null
    grep "90210" /test/city.json >/dev/null
    grep "90210" /test/state.json >/dev/null
    jq -e '.ok == true and .data.total_zipcodes > 0' /test/stats.json >/dev/null
    jq -e '.ok == true and (.data.zip | length) == 5' /test/random.json >/dev/null
    jq -e '.ok == true and (.data | length) > 0' /test/zipcodes.json >/dev/null
    grep "Total Zipcodes:" /test/stats.txt >/dev/null
    grep "Zip Code:" /test/random.txt >/dev/null
    jq -e '.ok == true' /test/me.json >/dev/null
    jq -e '.ok == true' /test/geoip.json >/dev/null
    grep "127.0.0.1" /test/geoip.txt >/dev/null
    jq -e '.ok == true' /test/geoip-batch.json >/dev/null
    grep "<main" /test/home.html >/dev/null
    grep "<main" /test/search.html >/dev/null
    grep "<title>" /test/about.html >/dev/null
    jq -e '.openapi' /test/openapi.json >/dev/null
    grep "<main" /test/swagger.html >/dev/null
    grep "<main" /test/graphql.html >/dev/null
    grep "<main" /test/security-thanks.html >/dev/null
    grep "<urlset" /test/sitemap.xml >/dev/null
    grep "<feed" /test/feed.xml >/dev/null
    grep "<rss" /test/rss.xml >/dev/null
    grep "/api/v1/zipcodes/search" /test/llms.txt >/dev/null
    grep "application/json" /test/headers/health-json.txt >/dev/null
    grep "text/plain" /test/headers/health-text.txt >/dev/null
    grep "text/html" /test/headers/health-html.txt >/dev/null
    /app/zipcodes-cli --server "$base" 90210 >/test/client-result.txt
    grep "Beverly Hills" /test/client-result.txt >/dev/null

    operator_token=$(awk "/^server:/ {inside=1; next} /^[^[:space:]#]/ {inside=0} inside && /^[[:space:]]+token:/ {sub(/^[[:space:]]+token:[[:space:]]*/, \"\"); gsub(/[\\\"\047]/, \"\"); print; exit}" /test/config/secrets.yml)
    [ -n "$operator_token" ] || { echo "operator token missing from secrets.yml" >&2; exit 1; }
    mcp_body='{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}'
    mcp_status=$(curl --silent --show-error --output /test/mcp-missing.json --write-out "%{http_code}" --request POST --header "Content-Type: application/json" --header "Accept: application/json, text/event-stream" --header "MCP-Protocol-Version: 2026-07-28" --header "Mcp-Method: tools/list" --data "$mcp_body" "$base/api/v1/server/mcp")
    [ "$mcp_status" = "401" ] || { echo "MCP request without a token returned $mcp_status, expected 401" >&2; exit 1; }
    mcp_status=$(curl --silent --show-error --output /test/mcp-invalid.json --write-out "%{http_code}" --request POST --header "Content-Type: application/json" --header "Accept: application/json, text/event-stream" --header "Authorization: Bearer invalid-token" --header "MCP-Protocol-Version: 2026-07-28" --header "Mcp-Method: tools/list" --data "$mcp_body" "$base/api/v1/server/mcp")
    [ "$mcp_status" = "401" ] || { echo "MCP request with invalid token returned $mcp_status, expected 401" >&2; exit 1; }
    mcp_status=$(curl --silent --show-error --output /test/mcp-operator.json --write-out "%{http_code}" --request POST --header "Content-Type: application/json" --header "Accept: application/json, text/event-stream" --header "Authorization: Bearer $operator_token" --header "MCP-Protocol-Version: 2026-07-28" --header "Mcp-Method: tools/list" --data "$mcp_body" "$base/api/v1/server/mcp")
    [ "$mcp_status" = "200" ] || { echo "MCP request with operator token returned $mcp_status, expected 200" >&2; exit 1; }
    jq -e '.result.tools | type == "array"' /test/mcp-operator.json >/dev/null

    prometheus_token=$(awk "/^server:/ {inside=1; next} /^[^[:space:]#]/ {inside=0} inside && /^  metrics:/ {metrics=1; next} inside && /^  [^[:space:]]/ {metrics=0} metrics && /^    auth:/ {auth=1; next} metrics && /^    [^[:space:]]/ {auth=0} auth && /^      tokens:/ {tokens=1; next} auth && /^      [^[:space:]]/ {tokens=0} tokens && /^        prometheus:/ {sub(/^[[:space:]]+prometheus:[[:space:]]*/, \"\"); gsub(/[\\\"\047]/, \"\"); print; exit}" /test/config/secrets.yml)
    [ -n "$prometheus_token" ] || { echo "Prometheus token missing from secrets.yml" >&2; exit 1; }
    metrics_status=$(curl --silent --show-error --output /test/metrics-missing.txt --write-out "%{http_code}" "$base/server/metrics")
    [ "$metrics_status" = "401" ] || { echo "Metrics request without a token returned $metrics_status, expected 401" >&2; exit 1; }
    curl --fail --silent --show-error --header "Authorization: Bearer $prometheus_token" "$base/server/metrics" >/test/metrics.txt
    grep "zipcodes_http_requests_total" /test/metrics.txt >/dev/null
CONTAINER

echo "Docker binary and HTTP checks passed."
# ex: ts=2 sw=2 et filetype=sh
