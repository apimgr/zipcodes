#!/usr/bin/env bash
# shellcheck shell=bash
# - - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202611290219-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  MIT
# @@ReadME            :  tests/run_tests.sh
# @@Copyright        :  Copyright (c) 2026 APIManager
# @@Created          :  Sunday, November 29, 2026 00:38 EST
# @@File             :  tests/run_tests.sh
# @@Description      :  Dispatch the project test scripts using Docker.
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

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
echo "Starting project tests with harness version ${VERSION}..."
if command -v docker >/dev/null 2>&1; then
  echo "Docker detected - running the basic tests..."
  exec "$script_dir/docker.sh" "$@"
fi

echo "ERROR: docker not found: every test script builds with Docker" >&2
echo "Install Docker: https://docker.com/" >&2
exit 69
# ex: ts=2 sw=2 et filetype=sh
