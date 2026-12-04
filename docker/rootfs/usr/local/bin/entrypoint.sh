#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202611290221-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  docs/installation.md
# @@Copyright        :  Copyright (c) 2026 APIManager
# @@Created          :  Sunday, November 29, 2026 00:38 EST
# @@File             :  docker/rootfs/usr/local/bin/entrypoint.sh
# @@Description      :  Launch the ZIPCODES server with container runtime defaults.
# @@Changelog        :  Set the complete documented container path defaults.
# @@TODO             :  None
# @@Other            :  Kept minimal; all settings are provided through environment defaults.
# @@Resource         :  AI.md PART 26
# @@Terminal App     :  no
# @@sudo/root        :  no
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2034,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202611290221-git"
set -eo pipefail

APP_NAME="zipcodes"
APP_BIN="/usr/local/bin/${APP_NAME}"

export TZ="${TZ:-America/New_York}"
export CONFIG_DIR="${CONFIG_DIR:-/config/${APP_NAME}}"
export DATA_DIR="${DATA_DIR:-/data/${APP_NAME}}"
export CACHE_DIR="${CACHE_DIR:-/data/${APP_NAME}/cache}"
export LOG_DIR="${LOG_DIR:-/data/log/${APP_NAME}}"
export DATABASE_DIR="${DATABASE_DIR:-/data/db/sqlite}"
export BACKUP_DIR="${BACKUP_DIR:-/data/backups/${APP_NAME}}"
export PORT="${PORT:-80}"
export LISTEN="${LISTEN:-[::]}"

FLAGS=(--address "$LISTEN" --port "$PORT")
if [[ "${DEBUG:-false}" == "true" ]]; then
  FLAGS+=(--debug)
fi

exec "$APP_BIN" "${FLAGS[@]}" "$@"
# ex: ts=2 sw=2 et filetype=sh
