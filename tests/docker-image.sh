#!/bin/sh
# shellcheck shell=sh
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202611290219-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  tests/docker-image.sh
# @@Copyright        :  Copyright (c) 2026 APIManager
# @@Created          :  Sunday, November 29, 2026 00:38 EST
# @@File             :  tests/docker-image.sh
# @@Description      :  Validate the built Docker image and its runtime endpoints.
# @@Changelog        :  Align test script metadata with project conventions.
# @@TODO             :  None
# @@Other            :  Requires Docker.
# @@Resource         :  AI.md PART 28
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/sh
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202611290219-git"
set -e

if [ "$#" -ne 1 ]; then
  echo "Usage: $0 IMAGE" >&2
  exit 2
fi
if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker is required for image validation" >&2
  exit 69
fi

project_dir=$(git rev-parse --show-toplevel)
project_name=$(basename "$project_dir")
project_org=$(sed -n 's/^project_org:[[:space:]]*//p' "$project_dir/IDEA.md" | head -n1 | tr -d '[:space:]')
if [ -z "$project_org" ]; then
  remote_path=$(git -C "$project_dir" remote get-url origin 2>/dev/null | sed -E 's|^[^:]+://[^/]+/||; s|^[^@]+@[^:]+:||; s|\.git$||')
  if [ -n "$remote_path" ]; then
    project_org=$(basename "$(dirname "$remote_path")")
  else
    project_org=$(basename "$(dirname "$project_dir")")
  fi
fi
image=$1
echo "Validating Docker image with harness version ${VERSION}..."
docker_timeout=${DOCKER_TIMEOUT:-3600}
image_check_timeout=${DOCKER_IMAGE_CHECK_TIMEOUT:-300}
repo_url=$(sed -n 's/^repo:[[:space:]]*//p' "$project_dir/IDEA.md" | head -n1 | tr -d '[:space:]')
license=$(sed -n 's/^license:[[:space:]]*//p' "$project_dir/IDEA.md" | head -n1 | tr -d '[:space:]')
image_description="$project_name - US ZIP code lookup and geographic search API"

if [ -z "$repo_url" ] || [ -z "$license" ]; then
  echo "ERROR: IDEA.md must define repo and license before image validation" >&2
  exit 1
fi
if ! docker image inspect "$image" >/dev/null 2>&1; then
  timeout -k 30 "$docker_timeout" docker pull "$image"
fi

random_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}

label_checker="$project_name-$(random_suffix)"
labels=$(docker image inspect --format '{{json .Config.Labels}}' "$image")
# The quoted jq program is passed literally to the container's jq process.
# shellcheck disable=SC2016
if ! printf '%s\n' "$labels" | timeout -k 30 120 docker run --rm --no-healthcheck --interactive --name "$label_checker" \
  --memory=512m --cpus=1 --cpu-shares=256 \
  --entrypoint jq casjaysdev/go:latest -e \
  --arg project "$project_name" \
  --arg org "$project_org" \
  --arg repo "$repo_url" \
  --arg license "$license" \
  --arg description "$image_description" \
  'type == "object" and
   .maintainer == $org and
   ."org.opencontainers.image.vendor" == $org and
   ."org.opencontainers.image.authors" == $org and
   ."org.opencontainers.image.title" == $project and
   ."org.opencontainers.image.base.name" == $project and
   ."org.opencontainers.image.description" == $description and
   ."org.opencontainers.image.licenses" == $license and
   ( ."org.opencontainers.image.created" | length) > 0 and
   ( ."org.opencontainers.image.version" | length) > 0 and
   ."org.opencontainers.image.schema-version" == ."org.opencontainers.image.version" and
   ( ."org.opencontainers.image.revision" | length) > 0 and
   ."org.opencontainers.image.url" == $repo and
   ."org.opencontainers.image.source" == $repo and
   ."org.opencontainers.image.documentation" == $repo and
   ."org.opencontainers.image.vcs-type" == "Git" and
   ."com.github.containers.toolbox" == "false"' >/dev/null; then
  echo "ERROR: Docker image labels do not match IDEA.md identity for ${project_org}/${project_name}" >&2
  exit 1
fi

tools_checker="$project_name-$(random_suffix)"
# This script is intentionally passed literally to the container shell.
# shellcheck disable=SC2016
timeout -k 30 120 docker run --rm --no-healthcheck --name "$tools_checker" \
  --memory=512m --cpus=1 --cpu-shares=256 --entrypoint sh "$image" -ec \
  'for executable in bash curl tor i2pd tini; do command -v "$executable" || exit 1; done'

app_container="$project_name-$(random_suffix)"
health_checker="$project_name-$(random_suffix)"
app_started=0
cleanup() {
  status=$?
  if [ "$app_started" -eq 1 ]; then
    docker stop "$app_container" >/dev/null 2>&1 || true
    docker rm "$app_container" >/dev/null 2>&1 || true
  fi
  exit "$status"
}
trap cleanup 0
trap 'exit 130' INT
trap 'exit 143' TERM

app_started=1
docker run --detach --stop-timeout=30 --name "$app_container" \
  --memory=1g --cpus=1 --cpu-shares=256 "$image" >/dev/null
# This health-check script is intentionally passed literally to the container shell.
# shellcheck disable=SC2016
if ! timeout -k 30 "$image_check_timeout" docker run --rm --no-healthcheck --name "$health_checker" \
  --memory=512m --cpus=1 --cpu-shares=256 --network "container:$app_container" \
  --env REQUIRE_OVERLAY="${REQUIRE_OVERLAY:-0}" casjaysdev/go:latest sh -ec '
    health_url=http://127.0.0.1:80/api/v1/server/healthz
    health_body=
    attempt=0
    while [ "$attempt" -lt 60 ]; do
      health_body=$(curl --fail --silent --max-time 2 --header "Accept: application/json" "$health_url" 2>/dev/null) && break
      attempt=$((attempt + 1))
      sleep 1
    done
    if [ -z "$health_body" ]; then
      echo "ERROR: image server did not expose its health route within 60 seconds" >&2
      exit 1
    fi
    if ! printf "%s" "$health_body" | jq -e ".checks.database == \"ok\" and .checks.cache == \"ok\" and .checks.disk == \"ok\" and .checks.scheduler == \"ok\" and .checks.data_zipcodes == \"ok\"" >/dev/null; then
      echo "ERROR: image server core health checks are not ready" >&2
      printf "%s\n" "$health_body" | jq ".status, .degraded_reasons, .checks" >&2
      exit 1
    fi
    tor_skipped=0
    i2p_skipped=0
    tor_status=$(printf "%s" "$health_body" | jq -er ".features.tor.status")
    attempt=0
    while [ "$tor_status" != healthy ] && [ "$attempt" -lt 180 ]; do
      if [ "$tor_status" = error ]; then
        echo "ERROR: image Tor health entered error state" >&2
        exit 1
      fi
      sleep 1
      health_body=$(curl --fail --silent --show-error --max-time 2 --header "Accept: application/json" "$health_url")
      tor_status=$(printf "%s" "$health_body" | jq -er ".features.tor.status")
      attempt=$((attempt + 1))
    done
    if [ "$tor_status" != healthy ]; then
      if [ "$REQUIRE_OVERLAY" = 1 ]; then
        echo "ERROR: Tor did not become healthy within 180 seconds" >&2
        exit 1
      fi
      if curl --fail --silent --max-time 5 https://check.torproject.org/ >/dev/null 2>&1; then
        echo "ERROR: outbound network is available but Tor is not healthy" >&2
        exit 1
      fi
      if [ "$tor_status" != starting ] && [ "$tor_status" != unavailable ]; then
        echo "ERROR: unexpected Tor health state: $tor_status" >&2
        exit 1
      fi
      if ! printf "%s" "$health_body" | jq -e "(.features.tor.status == \"starting\" or .features.tor.status == \"unavailable\") and .checks.tor == \"degraded\"" >/dev/null; then
        echo "ERROR: Tor outbound-network skip has an invalid health state" >&2
        exit 1
      fi
      tor_skipped=1
      echo "SKIP: no outbound network; Tor remains $tor_status" >&2
    fi
    i2p_enabled=$(printf "%s" "$health_body" | jq -er ".features.i2p.enabled")
    i2p_status=$(printf "%s" "$health_body" | jq -er ".features.i2p.status")
    attempt=0
    while [ "$i2p_enabled" = true ] && [ "$i2p_status" != healthy ] && [ "$attempt" -lt 180 ]; do
      sleep 1
      health_body=$(curl --fail --silent --show-error --max-time 2 --header "Accept: application/json" "$health_url")
      i2p_enabled=$(printf "%s" "$health_body" | jq -er ".features.i2p.enabled")
      i2p_status=$(printf "%s" "$health_body" | jq -er ".features.i2p.status")
      attempt=$((attempt + 1))
    done
    if [ "$i2p_enabled" = true ] && [ "$i2p_status" != healthy ]; then
      if [ "$REQUIRE_OVERLAY" = 1 ] || curl --fail --silent --max-time 5 https://check.torproject.org/ >/dev/null 2>&1; then
        echo "ERROR: I2P did not become healthy within 180 seconds" >&2
        exit 1
      fi
      if [ "$i2p_status" != starting ] && [ "$i2p_status" != unavailable ]; then
        echo "ERROR: unexpected I2P health state: $i2p_status" >&2
        exit 1
      fi
      if ! printf "%s" "$health_body" | jq -e "(.features.i2p.status == \"starting\" or .features.i2p.status == \"unavailable\") and .checks.i2p == \"degraded\"" >/dev/null; then
        echo "ERROR: I2P outbound-network skip has an invalid health state" >&2
        exit 1
      fi
      i2p_skipped=1
      printf "SKIP: no outbound network; I2P remains %s\n" "$i2p_status" >&2
    fi
    if [ "$tor_skipped" -eq 1 ] || [ "$i2p_skipped" -eq 1 ]; then
      printf "%s" "$health_body" | jq -e ".status == \"degraded\" and .checks.database == \"ok\" and .checks.cache == \"ok\" and .checks.disk == \"ok\" and .checks.scheduler == \"ok\" and .checks.data_zipcodes == \"ok\" and .checks.cve_nvd == \"ok\" and .checks.geoip_city_ipv4 == \"ok\" and .checks.geoip_city_ipv6 == \"ok\" and .checks.geoip_country == \"ok\" and .checks.geoip_asn == \"ok\" and (([.checks | to_entries[] | select(.value != \"ok\") | .key] - [\"tor\", \"i2p\"]) | length == 0)" >/dev/null
      if [ "$tor_skipped" -eq 1 ]; then printf "%s" "$health_body" | jq -e ".checks.tor == \"degraded\"" >/dev/null; fi
      if [ "$i2p_skipped" -eq 1 ]; then printf "%s" "$health_body" | jq -e ".checks.i2p == \"degraded\"" >/dev/null; fi
    else
      printf "%s" "$health_body" | jq -e ".status == \"healthy\" and ([.checks | to_entries[] | select(.value != \"ok\")] | length == 0) and .checks.database == \"ok\" and .checks.cache == \"ok\" and .checks.disk == \"ok\" and .checks.scheduler == \"ok\" and .checks.data_zipcodes == \"ok\" and .checks.cve_nvd == \"ok\" and .checks.geoip_city_ipv4 == \"ok\" and .checks.geoip_city_ipv6 == \"ok\" and .checks.geoip_country == \"ok\" and .checks.geoip_asn == \"ok\" and .checks.tor == \"ok\" and .checks.i2p == \"ok\"" >/dev/null
    fi
  '; then
  docker logs "$app_container" 2>&1 | sed -E 's/(([Tt][Oo][Kk][Ee][Nn]|[Pp]assword|[Ss]ecret|[Cc]redential)[^:=]*[=:][[:space:]]*)[^[:space:]]+/\1xxxxx/g' >&2
  exit 1
fi

echo "Docker image labels, packages, and core health checks passed; overlay health was verified or explicitly skipped."
# ex: ts=2 sw=2 et filetype=sh
