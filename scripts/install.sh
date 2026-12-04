#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202611290011-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  docs/installation.md
# @@Copyright        :  Copyright (c) 2025 APIManager
# @@Created          :  Thursday, September 03, 2026 14:53 EDT
# @@File             :  scripts/install.sh
# @@Description      :  Install the ZIPCODES server binary and systemd service.
# @@Changelog        :  Delegate Linux service setup to the server installer.
# @@TODO             :  None
# @@Other            :  Requires Linux, systemd, and root privileges.
# @@Resource         :  AI.md PART 23 and PART 24
# @@Terminal App     :  no
# @@sudo/root        :  yes
# @@Template         :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - - -
VERSION="202611290011-git"

set -eo pipefail

project_name="zipcodes"
install_path="/usr/local/bin/${project_name}"
project_tmp_root="${PROJECT_TMP_DIR:-${TMPDIR:-${HOME}/.local/tmp}/apimgr/zipcodes}"
binary_source="${ZIPCODES_BINARY:-${project_tmp_root}/go/bin/${project_name}}"

if ((EUID != 0)); then
  printf 'Error: this installer needs root privileges. Run it with sudo.\n' >&2
  exit 1
fi

if [[ "$(uname -s)" != "Linux" || ! -d /run/systemd/system ]]; then
  printf 'Error: this installer supports Linux hosts running systemd.\n' >&2
  printf 'Use the server binary with --service --install on another supported platform.\n' >&2
  exit 1
fi

if [[ ! -f "${binary_source}" ]]; then
  printf 'Error: server binary not found: %s\n' "${binary_source}" >&2
  printf "Build it with 'make build' or set ZIPCODES_BINARY to its path.\n" >&2
  exit 1
fi

printf 'Installing %s %s to %s...\n' "${project_name}" "${VERSION}" "${install_path}"
if [[ "${binary_source}" != "${install_path}" ]]; then
  install -o root -g root -m 0755 "${binary_source}" "${install_path}"
fi

printf 'Installing, enabling, and starting the systemd service...\n'
"${install_path}" --service --install

printf 'Installation complete. Check the service with: systemctl status %s\n' "${project_name}"

# - - - - - - - - - - - - - - - - - - - - - - - - - -
# ex: ts=2 sw=2 et filetype=sh
