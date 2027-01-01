#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202612040226-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  tests/incus.sh
# @@Copyright        :  Copyright (c) 2026 APIManager
# @@Created          :  Sunday, November 29, 2026 00:38 EST
# @@File             :  tests/incus.sh
# @@Description      :  Validate installed service lifecycle in Incus containers.
# @@Changelog        :  Use the pinned current Alpine stable branch for OpenRC tests.
# @@TODO             :  None
# @@Other            :  Requires Incus, Docker, and a usable system container.
# @@Resource         :  AI.md PART 28
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202612040226-git"
# Quoted command strings are evaluated inside the remote Incus guest.
# shellcheck disable=SC2016
set -eo pipefail

if [ "$#" -gt 1 ]; then
  echo "Usage: $0 [systemd|openrc|all]" >&2
  exit 2
fi
mode=${1:-all}
echo "Running Incus lifecycle checks with harness version ${VERSION}..."
case "$mode" in
  systemd | openrc) modes=$mode ;;
  all) modes='systemd openrc' ;;
  *)
    echo "Usage: $0 [systemd|openrc|all]" >&2
    exit 2
    ;;
esac
if ! command -v incus >/dev/null 2>&1; then
  echo "ERROR: incus is required for this test" >&2
  exit 69
fi
if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker is required to build the test binaries" >&2
  exit 69
fi

project_dir=$(git rev-parse --show-toplevel)
project_name=$(basename "$project_dir")
project_org=$(basename "$(dirname "$project_dir")")
internal_name=${INTERNAL_NAME:-$project_name}
internal_org=${INTERNAL_ORG:-$project_org}
ALPINE_STABLE="${ALPINE_STABLE:-3.25}"
incus_cpus=${INCUS_CPUS:-2}
incus_mem=${INCUS_MEM:-4GiB}
incus_priority=${INCUS_CPU_PRIORITY:-2}
op_timeout=${INCUS_OP_TIMEOUT:-60}
install_timeout=${INCUS_INSTALL_TIMEOUT:-900}
run_timeout=${INCUS_RUN_TIMEOUT:-3600}
umask 077
project_tmp_dir=${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/$project_org/$internal_name}
mkdir -p "$project_tmp_dir/runs"
runtime_dir=$(mktemp -d "$project_tmp_dir/runs/${internal_name}-XXXXXX")
instances=()
cleanup() {
  local instance
  for instance in "${instances[@]}"; do
    incus delete --force "$instance" >/dev/null 2>&1 || true
  done
  rm -rf "$runtime_dir"
}
trap cleanup EXIT INT TERM
bin_dir=${BINDIR:-$project_tmp_dir/go/bin}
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
mkdir -p "$bin_dir"

go_cache=${GO_CACHE:-$project_tmp_dir/go/mod}
go_build=${GO_BUILD:-$project_tmp_dir/go/build}
build_timeout=${DOCKER_TIMEOUT:-3600}
build_memory=${DOCKER_MEM:-4g}
build_cpus=${DOCKER_CPUS:-2}
build_cpu_shares=${DOCKER_CPU_SHARES:-256}

if [ "${SKIP_BUILD:-0}" = 1 ]; then
  for required_binary in "$bin_dir/$project_name" "$bin_dir/$project_name-cli"; do
    if [ ! -x "$required_binary" ]; then
      echo "ERROR: SKIP_BUILD=1 requires executable $required_binary" >&2
      exit 2
    fi
  done
else
  echo "Building host server and CLI binaries with the project Go toolchain..."
  mkdir -p "$go_cache" "$go_build"
  build_container_suffix=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
  build_container_name="${project_name}-${build_container_suffix}"
  timeout -k 30 "$build_timeout" docker run --rm --no-healthcheck --name "$build_container_name" \
    --memory="$build_memory" --cpus="$build_cpus" --cpu-shares="$build_cpu_shares" \
    -v "$project_dir:/app:ro" \
    -v "$project_tmp_dir:/project-tmp" \
    -v "$go_cache:/usr/local/share/go/pkg/mod" \
    -v "$go_build:/usr/local/share/go/cache" \
    -w /app -e PROJECT_TMP_DIR=/project-tmp -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e PROJECT_NAME="$project_name" -e BUILD_BIN_DIR="/project-tmp/$build_bin_dir" \
    casjaysdev/go:latest sh -c '
      set -eu
      mkdir -p "$BUILD_BIN_DIR"
      go build -buildvcs=false -gcflags "all=-N -l" -o "$BUILD_BIN_DIR/$PROJECT_NAME" ./src
      if [ -d src/client ]; then
        go build -buildvcs=false -gcflags "all=-N -l" -o "$BUILD_BIN_DIR/$PROJECT_NAME-cli" ./src/client
      fi
    '
fi

remote_suite=$(
  cat <<'REMOTE_SUITE'
set -eo pipefail
project_name=$PROJECT_NAME
service_name=${INTERNAL_NAME:-$PROJECT_NAME}
service_org=${INTERNAL_ORG:-$PROJECT_ORG}
api_path=/api/v1
failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures+1)); }
check() { description=$1; shift; if "$@" >/dev/null 2>&1; then echo "PASS: $description"; else fail "$description"; fi; }
wait_for() { limit=$1; shift; i=0; while [ "$i" -lt "$limit" ]; do "$@" >/dev/null 2>&1 && return 0; i=$((i+1)); sleep 2; done; return 1; }
__restart_service() {
  local supervisor_pid
  if "$project_name" --service restart >"$test_tmp/service-restart.log" 2>&1; then
    return 0
  fi
  echo "Service restart diagnostics:" >&2
  sed -E '/Admin token/ s/:.*/: <redacted>/' "$test_tmp/service-restart.log" >&2
  if [ "$INIT_MODE" = systemd ]; then
    systemctl status "$service_name" --no-pager >&2 || true
    journalctl -u "$service_name" -n 80 --no-pager >&2 || true
  else
    rc-service "$service_name" status >&2 || true
    echo "OpenRC pidfile: /var/run/$service_org-$service_name.pid" >&2
    cat "/var/run/$service_org-$service_name.pid" >&2 2>/dev/null || true
    echo "Application pidfile: /var/run/$service_org/$service_name/$service_name.pid" >&2
    cat "/var/run/$service_org/$service_name/$service_name.pid" >&2 2>/dev/null || true
    tail -n 80 "/var/log/$service_org/$service_name/error.log" 2>/dev/null | sed -E '/Admin token/ s/:.*/: <redacted>/' >&2 || true
    tail -n 80 "/var/log/$service_org/$service_name/server.log" 2>/dev/null | sed -E '/Admin token/ s/:.*/: <redacted>/' >&2 || true
  fi
  return 1
}
health() { curl -q -LSsf --max-time 10 -H 'Accept: application/json' "$api/server/healthz"; }
overlay_diagnostics() {
  echo 'Overlay recovery diagnostics:' >&2
  health | jq '{status, features: {tor: .features.tor, i2p: .features.i2p}, checks: {tor: .checks.tor, i2p: .checks.i2p}}' >&2 || true
  PORT="$(server_port)" "/usr/local/bin/$project_name" --status >&2 || true
  if [ "$INIT_MODE" = systemd ]; then
    journalctl -u "$service_name" -n 80 --no-pager >&2 || true
  else
    rc-service "$service_name" status >&2 || true
    tail -n 80 "/var/log/$service_org/$service_name/error.log" 2>/dev/null | sed -E '/Admin token/ s/:.*/: <redacted>/' >&2 || true
    tail -n 80 "/var/log/$service_org/$service_name/server.log" 2>/dev/null | sed -E '/Admin token/ s/:.*/: <redacted>/' >&2 || true
  fi
  tail -n 120 "/var/log/$service_org/$service_name/tor.log" 2>/dev/null >&2 || true
  tail -n 120 "/var/log/$service_org/$service_name/i2pd.log" 2>/dev/null >&2 || true
}
core_health_ready() { health | jq -e '.checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok"' >/dev/null; }
overlay_network_unavailable() {
  [ "${REQUIRE_OVERLAY:-0}" != 1 ] || return 1
  ! curl -q -LSsf --max-time 5 https://check.torproject.org/ >/dev/null 2>&1
}
server_port() { awk '/^server:/ {s=1; next} /^[^[:space:]#]/ {s=0} s && /^  port:/ {v=$2; gsub(/[^0-9,]/,"",v); sub(/,.*/,"",v); print v; exit}' "/etc/$service_org/$service_name/server.yml"; }
server_port_ready() { [ -n "$(server_port)" ]; }
i2p_disabled() { health | jq -e '.features.i2p.enabled == false and .features.i2p.status == "disabled"' >/dev/null; }
tor_address() { health | jq -e '.features.tor.hostname | test("^[a-z2-7]{56}\\.onion$")' >/dev/null; }
tor_disabled() { health | jq -e '.features.tor.enabled == false and .features.tor.status == "disabled"' >/dev/null; }
tor_check_ok() { health | jq -e '.checks.tor == "ok"' >/dev/null; }
tor_check_omitted() { health | jq -e '(.checks | has("tor")) == false' >/dev/null; }
i2p_enabled() { health | jq -e '.features.i2p.enabled == true' >/dev/null; }
i2p_address() { health | jq -e '.features.i2p.hostname | test("^[a-z2-7]{52}\\.b32\\.i2p$")' >/dev/null; }
i2p_check_ok() { health | jq -e '.checks.i2p == "ok"' >/dev/null; }
i2p_provider_missing() { health | jq -e '.features.i2p.enabled == false and .features.i2p.status == "disabled" and .features.i2p.provider == "none"' >/dev/null; }
i2p_check_omitted() { health | jq -e '(.checks | has("i2p")) == false' >/dev/null; }
if [ "$INIT_MODE" = systemd ]; then
  active() { systemctl is-active --quiet "$service_name"; }
  enabled() { systemctl is-enabled --quiet "$service_name"; }
  stopped() { ! active; }
  pid() { systemctl show -p MainPID --value "$service_name"; }
  unit=/etc/systemd/system/$service_name.service
else
  active() { rc-service "$service_name" status >/dev/null 2>&1; }
  enabled() { rc-update show default | grep "$service_name" >/dev/null; }
  stopped() { ! active; }
  pid() { cat "/var/run/$service_org/$service_name/$service_name.pid"; }
  unit=/etc/init.d/$service_name
fi

echo "[$INIT_MODE] Binary checks"
"$project_name" --version
"$project_name" --help >/dev/null
if [ -x "/usr/local/bin/$project_name-cli" ]; then
  "/usr/local/bin/$project_name-cli" --version
  "/usr/local/bin/$project_name-cli" --help >/dev/null
fi
guest_tmp_root=${TMPDIR:-$HOME/.local/tmp}/$PROJECT_ORG/$INTERNAL_NAME
mkdir -p "$guest_tmp_root/runs"
test_tmp=$(mktemp -d "$guest_tmp_root/runs/$INTERNAL_NAME-XXXXXX")
trap 'rm -rf "$test_tmp"' EXIT INT TERM
cp "/usr/local/bin/$project_name" "$test_tmp/renamed-server"
chmod +x "$test_tmp/renamed-server"
check 'renamed binary reports its basename in help' sh -c '"$1/renamed-server" --help 2>&1 | grep renamed-server >/dev/null' _ "$test_tmp"

echo "[$INIT_MODE] Service lifecycle"
"$project_name" --service --install
check 'service unit installed' test -f "$unit"
check 'service account exists' getent passwd "$service_name"
check 'service enabled at boot' wait_for 30 enabled
check 'service active after install' wait_for 30 active
config_file="/etc/$service_org/$service_name/server.yml"
if ! wait_for 30 test -f "$config_file"; then
  echo "ERROR: service did not generate $config_file" >&2
  if [ "$INIT_MODE" = systemd ]; then
    systemctl status "$service_name" --no-pager >&2 || true
    journalctl -u "$service_name" -n 80 --no-pager >&2 || true
  else
    rc-service "$service_name" status >&2 || true
    cat "/var/log/$service_org/$service_name/error.log" >&2 2>/dev/null || true
  fi
  exit 1
fi
overlay_test_dir="/etc/$service_org/$service_name/server.d"
install -d -o "$service_name" -g "$service_name" -m 0700 "$overlay_test_dir"
printf 'tor:\n  publish_address: true\ni2p:\n  publish_address: true\n' > "$overlay_test_dir/50-overlay-test.yml"
chown "$service_name:$service_name" "$overlay_test_dir/50-overlay-test.yml"
chmod 0600 "$overlay_test_dir/50-overlay-test.yml"
check 'server listen port persisted after install' wait_for 180 server_port_ready
port=$(server_port)
base=http://127.0.0.1:$port
api=$base$api_path
echo "[$INIT_MODE] Testing HTTP routes at $base"
check 'required core health checks are ready after install' wait_for 180 core_health_ready
first_pid=$(pid)
__restart_service
check 'service active after restart' wait_for 30 active
check 'required core health checks are ready after restart' wait_for 60 core_health_ready
check 'restart changes process id' test "$(pid)" != "$first_pid"
"$project_name" --service stop
check 'service stops' wait_for 30 stopped
"$project_name" --service start
check 'service starts' wait_for 30 active
check 'required core health checks are ready after start' wait_for 60 core_health_ready

echo "[$INIT_MODE] Public lookup routes"
port=$(server_port)
base=http://127.0.0.1:$port
api=$base$api_path
echo "[$INIT_MODE] Testing HTTP routes at $base"
for url in \
  "$api/zipcodes/90210" "$api/zipcodes/search?q=90210" "$api/zipcodes/autocomplete?q=902" \
  "$api/zipcodes/nearby?zip=90210&radius=10" "$api/zipcodes/city/Beverly%20Hills" \
  "$api/zipcodes/state/CA" "$api/zipcodes/stats" "$api/zipcodes/random" "$api/zipcodes.json" \
  "$api/me" "$api/geoip?ip=127.0.0.1" "$api/server/healthz"; do
  check "GET $url" curl -q -LSsf --max-time 15 "$url"
done
for url in "$api/zipcodes/90210.txt" "$api/zipcodes/stats.txt" "$api/zipcodes/random.txt" "$api/geoip.txt?ip=127.0.0.1" "$api/server/healthz.txt"; do
  check "GET $url" curl -q -LSsf --max-time 15 "$url"
done
for route in "/zipcodes/90210" "/zipcodes/search?q=90210" "/zipcodes/autocomplete?q=902" "/zipcodes/nearby?zip=90210&radius=10" "/zipcodes/city/Beverly%20Hills" "/zipcodes/state/CA" "/zipcodes/stats" "/zipcodes/random" "/zipcodes.json" "/me" "/geoip?ip=127.0.0.1"; do
  check "JSON $route" sh -c "curl -q -LSsf -H 'Accept: application/json' '$api$route' | jq -e '.ok == true' >/dev/null"
  check "text $route" curl -q -LSsf --max-time 15 -H 'Accept: text/plain' "$api$route"
done
for page in / /search /server/about /server/help /server/help/mcp /server/privacy /server/terms /server/preferences /server/preferences/sync /server/preferences/tokens /server/security /server/security/policy /server/security/thanks /server/dpo /server/docs/swagger /server/docs/graphql; do
  check "HTML $page" curl -q -LSsf --max-time 15 -H 'Accept: text/html' "$base$page"
  check "text $page" curl -q -LSsf --max-time 15 -H 'Accept: text/plain' "$base$page"
done
check 'ZIP route negotiates JSON' sh -c "curl -q -LSsf -H 'Accept: application/json' '$api/zipcodes/90210' | jq -e '.ok == true' >/dev/null"
check 'ZIP route negotiates text' sh -c "curl -q -LSsf -H 'Accept: text/plain' '$api/zipcodes/90210' | grep '90210' >/dev/null"
check 'search page renders SSR data' sh -c "curl -q -LSsf -H 'Accept: text/html' '$base/search?q=90210' | grep 'Beverly Hills' >/dev/null"
check 'search page supports text' sh -c "curl -q -LSsf -H 'Accept: text/plain' '$base/search?q=90210' | grep 'Beverly Hills' >/dev/null"
for asset in /sitemap.xml /feed.xml /rss.xml /robots.txt /.well-known/security.txt /favicon.ico /manifest.json /sw.js /llms.txt /.well-known/llms.txt /static/css/common.css /static/js/app.js; do
  check "static resource $asset" curl -q -LSsf --max-time 15 "$base$asset"
done

echo "[$INIT_MODE] Operator authentication"
secret_file="/etc/$service_org/$service_name/secrets.yml"
operator_token=$(awk '/^server:/ {inside=1; next} /^[^[:space:]#]/ {inside=0} inside && /^  operator_token:/ {sub(/^  operator_token:[[:space:]]*/, ""); gsub(/["\047]/, ""); print; exit}' "$secret_file")
if [ -z "$operator_token" ]; then
  echo "secrets.yml structure (values redacted):"
  sed -E 's/(:[[:space:]]*).*/: <redacted>/' "$secret_file" >&2
fi
check 'server.operator_token generated in secrets.yml' test -n "$operator_token"
cli_path="/usr/local/bin/${project_name}-cli"
: > "$test_tmp/cli.yml"
chmod 0600 "$test_tmp/cli.yml"
client_zip=$("$cli_path" --server "$base" --config "$test_tmp/cli.yml" --format json lookup 90210)
if printf '%s' "$client_zip" | jq -e '.city == "Beverly Hills"' >/dev/null 2>&1; then
  echo 'PASS: CLI reads a ZIP record'
else
  echo "CLI ZIP response did not match the expected record: $client_zip" >&2
  fail 'CLI reads a ZIP record'
fi
client_health=$("$cli_path" --server "$base" --config "$test_tmp/cli.yml" api GET /api/v1/server/healthz)
check 'CLI reports a documented health verdict' sh -c 'printf "%s" "$1" | jq -e "$2" >/dev/null' _ "$client_health" '
  (.status == "healthy" and ([.checks[] | select(. != "ok")] | length == 0)) or
  (.status == "degraded" and
    .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and
    .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and
    ([.checks | to_entries[] | select(.value != "ok") | .key] - ["tor", "i2p", "cve_nvd", "geoip_city_ipv4", "geoip_city_ipv6", "geoip_country", "geoip_asn"] | length == 0) and
    ([.checks | to_entries[] | select(.value != "ok") | .key] | length > 0) and
    (.checks.tor != "degraded" or (.features.tor.status == "starting" or .features.tor.status == "unavailable")) and
    (.checks.i2p != "degraded" or (.features.i2p.status == "starting" or .features.i2p.status == "unavailable"))
  )'
owner_response=$("$cli_path" --server "$base" --config "$test_tmp/cli.yml" api POST /api/v1/server/preferences/tokens/primary)
owner_token=$(printf '%s' "$owner_response" | jq -er '.data.owner_token')
linked_response=$("$cli_path" --server "$base" --config "$test_tmp/cli.yml" --token "$owner_token" api POST /api/v1/server/preferences/tokens '{"name":"incus-cli","expires":"30d"}')
linked_token=$(printf '%s' "$linked_response" | jq -er '.data.linked_token')
linked_auth=$("$cli_path" --server "$base" --config "$test_tmp/cli.yml" --token "$linked_token" api GET /api/v1/server/auth/check)
check 'CLI uses a linked owner token' sh -c 'printf "%s" "$1" | jq -e "$2" >/dev/null' _ "$linked_auth" '.data.kind == "owner"'
if "$cli_path" --server "$base" --config "$test_tmp/cli.yml" --token invalid-token api GET /api/v1/server/auth/check >"$test_tmp/cli-invalid.json" 2>"$test_tmp/cli-invalid.err"; then
  fail 'CLI rejects an invalid token'
else
  check 'CLI rejects an invalid token' test -s "$test_tmp/cli-invalid.err"
fi
mcp_body='{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}'
mcp_status=$(curl -q -sS -o "$test_tmp/mcp-missing.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'MCP-Protocol-Version: 2026-07-28' -H 'Mcp-Method: tools/list' --data "$mcp_body" "$api/server/mcp")
check 'MCP rejects missing token' test "$mcp_status" = 401
mcp_status=$(curl -q -sS -o "$test_tmp/mcp-invalid.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'Authorization: Bearer invalid-token' -H 'MCP-Protocol-Version: 2026-07-28' -H 'Mcp-Method: tools/list' --data "$mcp_body" "$api/server/mcp")
check 'MCP rejects invalid token' test "$mcp_status" = 401
mcp_status=$(curl -q -sS -o "$test_tmp/mcp-operator.json" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H "Authorization: Bearer $operator_token" -H 'MCP-Protocol-Version: 2026-07-28' -H 'Mcp-Method: tools/list' --data "$mcp_body" "$api/server/mcp")
check 'MCP accepts operator token' test "$mcp_status" = 200
prometheus_token=$(awk '
  /^metric:/ { metrics=1; next }
  /^[^[:space:]#]/ { metrics=0 }
  metrics && /^  prometheus:/ { prometheus=1; next }
  metrics && /^  [^[:space:]#]/ { prometheus=0 }
  prometheus && /^    token:/ {
    sub(/^    token:[[:space:]]*/, "")
    gsub(/["\047]/, "")
    print
    exit
  }
' "$secret_file")
check 'Prometheus token generated in secrets.yml' test -n "$prometheus_token"
metrics_status=$(curl -q -sS -o "$test_tmp/metrics-missing.txt" -w '%{http_code}' "$base/server/metrics")
check 'metrics rejects missing token' test "$metrics_status" = 401
if [ -n "$prometheus_token" ] && metrics_status=$(curl -q -sS -o "$test_tmp/metrics-authenticated.txt" -w '%{http_code}' -H "Authorization: Bearer $prometheus_token" "$base/server/metrics") && [ "$metrics_status" = 200 ] && grep -q 'zipcodes_http_requests_total' "$test_tmp/metrics-authenticated.txt"; then
  echo 'PASS: metrics accepts its service token'
else
  echo "Authenticated metrics check failed with HTTP ${metrics_status:-unavailable}." >&2
  fail 'metrics accepts its service token'
fi

echo "[$INIT_MODE] Tor and I2P service features"
check 'Tor package installed' command -v tor
check 'I2P package installed' command -v i2pd
check 'default I2P state is disabled for system container' i2p_disabled
tor_skipped=0
i2p_skipped=0
for seconds in $(seq 1 "${TOR_WAIT:-300}"); do
  [ "$(health | jq -r '.features.tor.status')" = healthy ] && break
  sleep 1
done
if [ "$(health | jq -r '.features.tor.status')" = healthy ]; then
  if ! health | jq -e '.checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and .checks.tor == "ok"' >/dev/null; then
    health | jq '{status, pending_restart, restart_reason, degraded_reasons, checks}' >&2 || true
    fail 'healthy Tor feature did not report ready component checks'
  fi
  check 'Tor reports a v3 onion address' tor_address
  check 'Tor health check is ok' tor_check_ok
  check 'Tor hostname persisted' test -s "/var/lib/$service_org/$service_name/tor/site/hostname"
  for dir in "/etc/$service_org/$service_name/tor" "/var/lib/$service_org/$service_name/tor" "/var/lib/$service_org/$service_name/tor/site"; do
    check "$dir is mode 700" sh -c 'test "$(stat -c %a "$1")" = 700' _ "$dir"
  done
else
  if overlay_network_unavailable; then
    health | jq -e '.status == "degraded" and .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and (.features.tor.status == "starting" or .features.tor.status == "unavailable") and .checks.tor == "degraded"' >/dev/null || fail 'Tor outbound-network skip has an invalid degraded health state'
    tor_skipped=1
    echo "SKIP: Tor bootstrap requires outbound network; overlay health was not counted as full health" >&2
  else
    overlay_diagnostics
    fail "Tor did not become healthy within ${TOR_WAIT:-300}s despite outbound network access"
  fi
fi
tor_binary=$(readlink -f "$(command -v tor)")
mv "$tor_binary" "$tor_binary.hidden"
__restart_service
check 'required core health checks stay ready when optional Tor provider is missing' wait_for 60 core_health_ready
check 'Tor is disabled when its provider is missing' tor_disabled
check 'Tor health key is omitted without provider' tor_check_omitted
mv "$tor_binary.hidden" "$tor_binary"
__restart_service
check 'required core health checks stay ready after restoring Tor provider' wait_for 60 core_health_ready
for seconds in $(seq 1 "${TOR_WAIT:-300}"); do
  [ "$(health | jq -r '.features.tor.status')" = healthy ] && break
  sleep 1
done
if [ "$(health | jq -r '.features.tor.status')" != healthy ] && overlay_network_unavailable; then
  tor_skipped=1
  echo "SKIP: Tor bootstrap after provider restoration requires outbound network" >&2
elif [ "$(health | jq -r '.features.tor.status')" != healthy ]; then
  overlay_diagnostics
  fail 'Tor did not recover after provider restoration while outbound network was available'
fi
install -d -o "$service_name" -g "$service_name" -m 0700 "/etc/$service_org/$service_name/server.d"
printf 'i2p:\n  enabled: true\n' > "/etc/$service_org/$service_name/server.d/50-i2p.yml"
chown "$service_name:$service_name" "/etc/$service_org/$service_name/server.d/50-i2p.yml"
chmod 0600 "/etc/$service_org/$service_name/server.d/50-i2p.yml"
__restart_service
check 'I2P enabled after drop-in' wait_for 60 i2p_enabled
for seconds in $(seq 1 "${I2P_WAIT:-600}"); do
  [ "$(health | jq -r '.features.i2p.status')" = healthy ] && break
  sleep 1
done
if [ "$(health | jq -r '.features.i2p.status')" = healthy ]; then
  health | jq -e '
    .checks.i2p == "ok" and .checks.database == "ok" and .checks.cache == "ok" and
    .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and
    (
      (.status == "healthy" and ([.checks[] | select(. != "ok")] | length == 0)) or
      (.status == "degraded" and
        ([.checks | to_entries[] | select(.value != "ok") | .key] - ["tor", "cve_nvd", "geoip_city_ipv4", "geoip_city_ipv6", "geoip_country", "geoip_asn"] | length == 0) and
        ([.checks | to_entries[] | select(.value != "ok") | .key] | length > 0)
      )
    )' >/dev/null || fail 'healthy I2P fixture has invalid overall health'
  check 'I2P hostname is a base32 destination' i2p_address
  check 'I2P health check is ok' i2p_check_ok
  check 'I2P destination key persisted' sh -c 'find "/var/lib/$1/$2/i2p/site" -type f -size +0 | grep . >/dev/null' _ "$service_org" "$service_name"
else
  if overlay_network_unavailable; then
    health | jq -e '.status == "degraded" and .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and (.features.i2p.status == "starting" or .features.i2p.status == "unavailable") and .checks.i2p == "degraded"' >/dev/null || fail 'I2P outbound-network skip has an invalid degraded health state'
    i2p_skipped=1
    echo "SKIP: I2P bootstrap requires outbound network; overlay health was not counted as full health" >&2
  else
    fail "I2P did not become healthy within ${I2P_WAIT:-600}s despite outbound network access"
  fi
fi
health_body=$(health)
if printf '%s' "$health_body" | jq -e '.checks.tor == "degraded"' >/dev/null && [ "$tor_skipped" -eq 0 ] && ! overlay_network_unavailable; then
  echo "Tor health is degraded; waiting up to ${TOR_WAIT:-300}s for managed recovery" >&2
  for seconds in $(seq 1 "${TOR_WAIT:-300}"); do
    sleep 1
    health_body=$(health) || continue
    if ! printf '%s' "$health_body" | jq -e '.checks.tor == "degraded"' >/dev/null; then
      break
    fi
  done
fi
if ! printf '%s' "$health_body" | jq -e '.checks | has("database") and has("cache") and has("disk") and has("scheduler") and has("data_zipcodes") and has("cve_nvd") and has("geoip_city_ipv4") and has("geoip_city_ipv6") and has("geoip_country") and has("geoip_asn")' >/dev/null; then
  fail 'required component health checks are missing from the response'
fi
if printf '%s' "$health_body" | jq -e '.status == "healthy"' >/dev/null; then
  printf '%s' "$health_body" | jq -e '[.checks | to_entries[] | select(.value != "ok")] | length == 0' >/dev/null || fail 'healthy status contains a non-ready health check'
else
  if ! printf '%s' "$health_body" | jq -e '.status == "degraded" and .checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok" and (([.checks | to_entries[] | select(.value != "ok") | .key] - ["tor", "i2p", "cve_nvd", "geoip_city_ipv4", "geoip_city_ipv6", "geoip_country", "geoip_asn"]) | length == 0)' >/dev/null; then
    printf '%s' "$health_body" | jq '{status, degraded_reasons, features, checks}' >&2 || true
    fail 'degraded overall health has an unexpected non-ready check'
  fi
  if printf '%s' "$health_body" | jq -e '.checks.cve_nvd != null and .checks.cve_nvd != "ok"' >/dev/null; then
    if [ ! -s "/var/lib/$service_org/$service_name/security/cve/nvd.json" ] && printf '%s' "$health_body" | jq -e '.checks.cve_nvd == "error"' >/dev/null; then
      echo 'SKIP: no validated first-run NVD copy; cve_nvd correctly reports error' >&2
    else
      fail 'cve_nvd is non-ready despite an available validated-copy state'
    fi
  fi
  if printf '%s' "$health_body" | jq -e '[.checks.geoip_city_ipv4, .checks.geoip_city_ipv6, .checks.geoip_country, .checks.geoip_asn] | any(. != null and . != "ok")' >/dev/null; then
    geoip_unavailable=0
    for dataset in 'geoip_city_ipv4 dbip-city-ipv4.mmdb' 'geoip_city_ipv6 dbip-city-ipv6.mmdb' 'geoip_country user-country.mmdb' 'geoip_asn origin-asn.mmdb'; do
      set -- $dataset
      dataset_status=$(printf '%s' "$health_body" | jq -r ".checks.$1 // \"omitted\"")
      if [ "$dataset_status" = degraded ] && [ ! -s "/var/lib/$service_org/$service_name/security/geoip/$2" ]; then
        geoip_unavailable=1
      elif [ "$dataset_status" != ok ]; then
        fail "GeoIP dataset $1 has unexpected health $dataset_status"
      fi
    done
    if [ "$geoip_unavailable" -eq 1 ]; then
      echo 'SKIP: missing first-run GeoIP copies are correctly degraded' >&2
    else
      fail 'GeoIP dataset health is non-ready despite an available validated-copy state'
    fi
  fi
  if printf '%s' "$health_body" | jq -e '.checks.tor == "degraded"' >/dev/null; then
    if [ "$(printf '%s' "$health_body" | jq -r '.features.tor.status')" = unavailable ] && { [ "$tor_skipped" -eq 1 ] || overlay_network_unavailable; }; then
      tor_skipped=1
      echo 'SKIP: unavailable Tor is degraded while overlay network is unavailable' >&2
    else
      overlay_diagnostics
      fail 'Tor check is degraded without a documented overlay skip'
    fi
  fi
  if printf '%s' "$health_body" | jq -e '.checks.i2p == "degraded"' >/dev/null; then
    if [ "$(printf '%s' "$health_body" | jq -r '.features.i2p.status')" = unavailable ] && { [ "$i2p_skipped" -eq 1 ] || overlay_network_unavailable; }; then
      i2p_skipped=1
      echo 'SKIP: unavailable I2P is degraded while overlay network is unavailable' >&2
    else
      overlay_diagnostics
      fail 'I2P check is degraded without a documented overlay skip'
    fi
  fi
  echo 'Overall service health is degraded; no full-health pass was recorded.' >&2
fi
check 'I2P provider remains installed during enabled run' command -v i2pd
i2pd_binary=$(readlink -f "$(command -v i2pd)")
if [ "$INIT_MODE" = systemd ]; then
  systemctl stop i2pd 2>/dev/null || true
elif [ "$INIT_MODE" = openrc ]; then
  rc-service i2pd stop 2>/dev/null || true
fi
mv "$i2pd_binary" "$i2pd_binary.hidden"
__restart_service
check 'I2P is disabled without its provider' wait_for 60 i2p_provider_missing
check 'I2P health key is omitted without provider' wait_for 60 i2p_check_omitted
mv "$i2pd_binary.hidden" "$i2pd_binary"
rm -f "/etc/$service_org/$service_name/server.d/50-i2p.yml"
__restart_service
check 'I2P is disabled after restoring its provider without enabling it' wait_for 60 i2p_disabled
check 'required core health checks stay ready after restoring I2P provider' wait_for 60 core_health_ready

echo "[$INIT_MODE] Service remains enabled before reboot"
check 'service enabled before container restart' enabled
[ "$failures" -eq 0 ] || exit 1
REMOTE_SUITE
)

iexec() {
  local limit=$1 instance=$2
  shift 2
  timeout "$limit" incus exec "$instance" -- "$@"
}
host_check() {
  local description=$1
  shift
  if "$@"; then
    echo "PASS: $description"
  else
    echo "FAIL: $description" >&2
    return 1
  fi
}
wait_boot() {
  local instance=$1 init=$2 state ready=0
  for _ in $(seq 1 60); do
    if iexec "$op_timeout" "$instance" true >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 1
  done
  [ "$ready" -eq 1 ] || {
    echo "ERROR: Incus instance $instance did not become ready" >&2
    return 1
  }
  if [ "$init" = systemd ]; then
    ready=0
    for _ in $(seq 1 90); do
      state=$(iexec "$op_timeout" "$instance" systemctl is-system-running 2>/dev/null || true)
      if [ -n "$state" ] && [ "$state" != starting ]; then
        ready=1
        break
      fi
      sleep 1
    done
    [ "$ready" -eq 1 ] || {
      echo "ERROR: systemd did not finish booting in $instance" >&2
      return 1
    }
  else
    ready=0
    for _ in $(seq 1 60); do
      if iexec "$op_timeout" "$instance" test -d /run/openrc >/dev/null 2>&1; then
        ready=1
        break
      fi
      sleep 1
    done
    [ "$ready" -eq 1 ] || {
      echo "ERROR: OpenRC did not become ready in $instance" >&2
      return 1
    }
  fi
}
run_mode() {
  local init=$1 image instance package_command
  if [ "$init" = systemd ]; then
    image=images:debian/trixie
    package_command='apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq bash curl jq file tor i2pd'
  else
    image="images:alpine/${ALPINE_STABLE}"
    package_command='for attempt in 1 2 3; do if apk add --no-cache bash curl jq file tor i2pd tzdata ca-certificates; then exit 0; fi; sleep "$((attempt * 5))"; done; exit 1'
  fi
  local suffix
  suffix=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
  instance="${project_name}-${suffix}-${init}"
  if incus info "$instance" >/dev/null 2>&1; then
    echo "ERROR: refusing to reuse existing Incus instance: $instance" >&2
    return 1
  fi
  echo "Launching $image as $instance..."
  timeout "$op_timeout" incus launch "$image" "$instance" -c limits.cpu="$incus_cpus" -c limits.memory="$incus_mem" -c limits.cpu.priority="$incus_priority"
  instances+=("$instance")
  wait_boot "$instance" "$init"
  if [ "$init" = systemd ]; then
    timeout "$install_timeout" incus exec "$instance" -- bash -c "$package_command"
    iexec "$op_timeout" "$instance" systemctl disable --now tor.service tor@default.service i2pd.service >/dev/null 2>&1 || true
  else
    timeout "$install_timeout" incus exec "$instance" -- sh -c "$package_command"
    iexec "$op_timeout" "$instance" sh -c 'rc-service tor stop >/dev/null 2>&1 || true; rc-service i2pd stop >/dev/null 2>&1 || true; rc-update del tor >/dev/null 2>&1 || true; rc-update del i2pd >/dev/null 2>&1 || true'
  fi
  timeout "$op_timeout" incus file push "$bin_dir/$project_name" "$instance/usr/local/bin/"
  iexec "$op_timeout" "$instance" chmod +x "/usr/local/bin/$project_name"
  if [ -f "$bin_dir/$project_name-cli" ]; then
    timeout "$op_timeout" incus file push "$bin_dir/$project_name-cli" "$instance/usr/local/bin/"
    iexec "$op_timeout" "$instance" chmod +x "/usr/local/bin/$project_name-cli"
  fi
  printf '%s\n' "$remote_suite" | timeout "$run_timeout" incus exec "$instance" -- env INIT_MODE="$init" PROJECT_NAME="$project_name" PROJECT_ORG="$project_org" INTERNAL_NAME="$internal_name" INTERNAL_ORG="$internal_org" REQUIRE_OVERLAY="${REQUIRE_OVERLAY:-0}" TOR_WAIT="${TOR_WAIT:-300}" I2P_WAIT="${I2P_WAIT:-600}" bash -s
  echo "Restarting $instance to verify service persistence..."
  if ! timeout "$op_timeout" incus restart "$instance"; then
    echo "Incus restart diagnostics for $instance:" >&2
    incus info "$instance" --show-log 2>&1 | tail -n 40 >&2 || true
    return 1
  fi
  wait_boot "$instance" "$init"
  if [ "$init" = systemd ]; then
    if ! iexec "$op_timeout" "$instance" bash -c 'for _ in $(seq 1 60); do systemctl is-active --quiet "$1" && exit 0; sleep 1; done; systemctl show -p LoadState,ActiveState,SubState,Result,ExecMainStatus,ExecMainStartTimestamp "$1" >&2; exit 1' _ "$internal_name"; then
      return 1
    fi
    iexec "$op_timeout" "$instance" systemctl is-enabled --quiet "$internal_name"
  else
    iexec "$op_timeout" "$instance" bash -c 'for _ in $(seq 1 60); do rc-service "$1" status >/dev/null 2>&1 && exit 0; sleep 1; done; rc-service "$1" status >&2; exit 1' _ "$internal_name"
    iexec "$op_timeout" "$instance" rc-update show default | grep "$internal_name" >/dev/null
  fi
  # Variables in these quoted commands expand inside the Incus guest.
  # shellcheck disable=SC2016
  iexec "$op_timeout" "$instance" bash -c 'set -e; org="$1"; name="$2"; port=$(awk '\''/^server:/ {s=1; next} /^[^[:space:]#]/ {s=0} s && /^  port:/ {v=$2; gsub(/[^0-9,]/,"",v); sub(/,.*/,"",v); print v; exit}'\'' "/etc/$org/$name/server.yml"); for _ in $(seq 1 60); do if curl -q -LSsf --max-time 5 -H "Accept: application/json" "http://127.0.0.1:$port/api/v1/server/healthz" | jq -e '\''.checks.database == "ok" and .checks.cache == "ok" and .checks.disk == "ok" and .checks.scheduler == "ok" and .checks.data_zipcodes == "ok"'\'' >/dev/null; then exit 0; fi; sleep 1; done; systemctl show -p LoadState,ActiveState,SubState,Result,ExecMainStatus,ExecMainStartTimestamp "$name" >&2; exit 1' _ "$internal_org" "$internal_name"
  # shellcheck disable=SC2016
  iexec "$op_timeout" "$instance" bash -c 'test -s "/var/lib/$1/$2/db/server.db"' _ "$internal_org" "$internal_name"
  iexec "$op_timeout" "$instance" "/usr/local/bin/$project_name" --service --disable
  if [ "$init" = systemd ]; then
    if iexec "$op_timeout" "$instance" systemctl is-enabled --quiet "$project_name"; then
      echo "Service remained enabled after disable" >&2
      return 1
    fi
    if iexec "$op_timeout" "$instance" systemctl is-active --quiet "$project_name"; then
      echo "Service remained active after disable" >&2
      return 1
    fi
  else
    if iexec "$op_timeout" "$instance" rc-update show default | grep "$project_name" >/dev/null; then
      echo "Service remained enabled after disable" >&2
      return 1
    fi
    if iexec "$op_timeout" "$instance" rc-service "$project_name" status; then
      echo "Service remained active after disable" >&2
      return 1
    fi
  fi
  iexec "$op_timeout" "$instance" "/usr/local/bin/$project_name" --service --install
  iexec "$op_timeout" "$instance" bash -c "printf 'y\\n' | /usr/local/bin/$project_name --service --uninstall"
  if ! host_check 'configuration removed by uninstall' iexec "$op_timeout" "$instance" test ! -e "/etc/$internal_org/$internal_name"; then
    iexec "$op_timeout" "$instance" find "/etc/$internal_org" -maxdepth 3 -print >&2 || true
    return 1
  fi
  host_check 'data removed by uninstall' iexec "$op_timeout" "$instance" test ! -d "/var/lib/$internal_org/$internal_name"
  host_check 'cache removed by uninstall' iexec "$op_timeout" "$instance" test ! -d "/var/cache/$internal_org/$internal_name"
  host_check 'logs removed by uninstall' iexec "$op_timeout" "$instance" test ! -d "/var/log/$internal_org/$internal_name"
  host_check 'backup directory removed by uninstall' iexec "$op_timeout" "$instance" test ! -d "/mnt/Backups/$internal_org/$internal_name"
  host_check 'service user removed by uninstall' iexec "$op_timeout" "$instance" sh -c '! grep -q "^$1:" /etc/passwd' _ "$internal_name"
  host_check 'service group removed by uninstall' iexec "$op_timeout" "$instance" sh -c '! grep -q "^$1:" /etc/group' _ "$internal_name"
}

for init in $modes; do
  run_mode "$init"
done
echo "Incus test suite completed for: $modes"
# ex: ts=2 sw=2 et filetype=sh
